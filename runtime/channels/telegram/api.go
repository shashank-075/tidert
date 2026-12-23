package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

const (
	pollSeconds = 50
	maxCaption  = 1024
	maxPhoto    = 10 << 20
	// topicMark separates a chat from its topic in a chat id.
	topicMark = "/"
)

var noPreview = map[string]any{"is_disabled": true}

var client = &http.Client{Transport: &http.Transport{
	Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 64,
	IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
	// Longer than a poll that finds nothing.
	ResponseHeaderTimeout: (pollSeconds + 20) * time.Second,
}}

func (p *plugin) Send(ctx context.Context, in channel.SendParams) (channel.SendResult, error) {
	b, err := p.bot(in.Instance)
	if err != nil {
		return channel.SendResult{}, err
	}
	to := target(in.Target.ChatID)
	switch m := in.Message; {
	case m.Type == channel.MessageText:
		return b.write(ctx, to, m.Text)
	case m.Type == channel.MessageChoices && len(m.Choices) > 0 && len(m.Choices) <= maxButtons:
		rows := make([][]map[string]any, len(m.Choices))
		for i, c := range m.Choices {
			rows[i] = []map[string]any{{"text": c.Label, "callback_data": c.ID}}
		}
		to["reply_markup"] = map[string]any{"inline_keyboard": rows}
		return b.write(ctx, to, m.Text)
	case m.Type == channel.MessageFile && m.File != nil:
		return b.sendFile(ctx, to, *m.File)
	default:
		return channel.SendResult{}, channel.Errorf(channel.CodeUnsupported, "Telegram does not send this %q", m.Type)
	}
}

func target(chat string) map[string]any {
	id, topic, _ := strings.Cut(chat, topicMark)
	out := map[string]any{"chat_id": id}
	if n, err := strconv.ParseInt(topic, 10, 64); err == nil {
		out["message_thread_id"] = n
	}
	return out
}

type sent struct {
	ID int64 `json:"message_id"`
}

func (s sent) result() channel.SendResult {
	if s.ID == 0 {
		return channel.SendResult{}
	}
	return channel.SendResult{MessageID: strconv.FormatInt(s.ID, 10)}
}

func (b *bot) write(ctx context.Context, body map[string]any, text string) (channel.SendResult, error) {
	body["text"], body["parse_mode"], body["link_preview_options"] = render(text), "HTML", noPreview
	var out sent
	err := b.call(ctx, "sendMessage", body, &out)
	if badFormat(err) {
		// Better the message without its style than no message.
		delete(body, "parse_mode")
		body["text"] = text
		err = b.call(ctx, "sendMessage", body, &out)
	}
	return out.result(), err
}

// methodOf is how Telegram shows a file. What it cannot show as such is sent as a document.
func methodOf(mime string, size int64) (method, field string) {
	switch {
	case mime == "audio/ogg" || mime == "audio/opus":
		return "sendVoice", "voice"
	case (mime == "image/jpeg" || mime == "image/png") && size <= maxPhoto:
		return "sendPhoto", "photo"
	case mime == "video/mp4":
		return "sendVideo", "video"
	case mime == "audio/mpeg" || mime == "audio/mp4":
		return "sendAudio", "audio"
	}
	return "sendDocument", "document"
}

func (b *bot) sendFile(ctx context.Context, to map[string]any, f channel.OutboundFile) (channel.SendResult, error) {
	content, err := os.Open(f.Path)
	if err != nil {
		return channel.SendResult{}, err
	}
	defer func() { _ = content.Close() }()
	info, err := content.Stat()
	if err != nil {
		return channel.SendResult{}, err
	}
	if info.Size() > maxFileBytes {
		return channel.SendResult{}, channel.Errorf(channel.CodeTooLarge, "Telegram takes files of 50 MB at most")
	}
	mime, _, _ := strings.Cut(f.MIME, ";")
	mime = cmp.Or(strings.TrimSpace(mime), "application/octet-stream")
	fields := map[string]string{"chat_id": to["chat_id"].(string)}
	if topic, ok := to["message_thread_id"].(int64); ok {
		fields["message_thread_id"] = strconv.FormatInt(topic, 10)
	}
	if f.Caption != "" {
		fields["caption"], fields["parse_mode"] = render(cut(f.Caption, maxCaption)), "HTML"
	}
	method, field := methodOf(mime, info.Size())
	var out sent
	for {
		// Its own reader each time: a refusal may come while the file is still being sent.
		err := b.upload(ctx, method, fields, field, f.Name, mime, io.NewSectionReader(content, 0, info.Size()), info.Size(), &out)
		switch {
		case badFormat(err) && fields["parse_mode"] != "":
			delete(fields, "parse_mode")
			fields["caption"] = cut(f.Caption, maxCaption)
		case badRequest(err) && field != "document":
			// Telegram refuses some pictures, by their proportions for example, and takes them as documents.
			method, field = "sendDocument", "document"
		default:
			return out.result(), err
		}
	}
}

func (b *bot) upload(ctx context.Context, method string, fields map[string]string, field, name, mime string, content io.Reader, size int64, out any) error {
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	head := textproto.MIMEHeader{}
	head.Set("Content-Disposition", multipart.FileContentDisposition(field, name))
	head.Set("Content-Type", mime)
	if _, err := w.CreatePart(head); err != nil {
		return err
	}
	start := bytes.Clone(form.Bytes())
	form.Reset()
	if err := w.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.address(method), io.MultiReader(bytes.NewReader(start), content, &form))
	if err != nil {
		return b.clean(err)
	}
	req.ContentLength = int64(len(start)) + size + int64(form.Len())
	req.Header.Set("Content-Type", w.FormDataContentType())
	return b.do(req, out)
}

func (p *plugin) Typing(ctx context.Context, in channel.TypingParams) error {
	b, err := p.bot(in.Instance)
	if err != nil {
		return err
	}
	body := target(in.Target.ChatID)
	body["action"] = "typing"
	return b.call(ctx, "sendChatAction", body, nil)
}

func (p *plugin) FetchMedia(ctx context.Context, in channel.MediaFetchParams) (channel.Media, error) {
	b, err := p.bot(in.Instance)
	if err != nil {
		return channel.Media{}, err
	}
	var about struct {
		Path string `json:"file_path"`
		Size int64  `json:"file_size"`
	}
	if err := b.call(ctx, "getFile", map[string]any{"file_id": in.Ref}, &about); err != nil {
		if strings.Contains(err.Error(), "file is too big") {
			return channel.Media{}, channel.Errorf(channel.CodeTooLarge, "Telegram gives bots files of %d MB at most", maxDownload>>20)
		}
		return channel.Media{}, err
	}
	tooLarge := channel.Errorf(channel.CodeTooLarge, "the file is larger than %d bytes", in.MaxBytes)
	if in.MaxBytes > 0 && about.Size > in.MaxBytes {
		return channel.Media{}, tooLarge
	}
	if about.Path == "" {
		return channel.Media{}, channel.Temporary(0, "Telegram gave no address for the file")
	}
	address := b.base + "/file/bot" + b.token + "/" + (&url.URL{Path: about.Path}).EscapedPath()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return channel.Media{}, b.clean(err)
	}
	res, err := client.Do(req)
	if err != nil {
		return channel.Media{}, channel.Temporary(0, "the file could not be downloaded: %v", b.clean(err))
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return channel.Media{}, channel.Temporary(0, "the file could not be downloaded: Telegram answered %d", res.StatusCode)
	}
	to, err := os.Create(in.Path)
	if err != nil {
		return channel.Media{}, err
	}
	from := io.Reader(res.Body)
	if in.MaxBytes > 0 {
		from = io.LimitReader(res.Body, in.MaxBytes+1)
	}
	size, err := io.Copy(to, from)
	if closed := to.Close(); err == nil {
		err = closed
	}
	switch {
	case err != nil:
		return channel.Media{}, channel.Temporary(0, "the file was cut: %v", b.clean(err))
	case in.MaxBytes > 0 && size > in.MaxBytes:
		return channel.Media{}, tooLarge
	}
	// The kind of the file came with the message: Telegram does not repeat it here.
	return channel.Media{Size: size}, nil
}

func (b *bot) address(method string) string { return b.base + "/bot" + b.token + "/" + method }

func (b *bot) call(ctx context.Context, method string, body, out any) error {
	if body == nil {
		body = struct{}{}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.address(method), bytes.NewReader(raw))
	if err != nil {
		return b.clean(err)
	}
	req.Header.Set("Content-Type", "application/json")
	return b.do(req, out)
}

func (b *bot) do(req *http.Request, out any) error {
	res, err := client.Do(req)
	if err != nil {
		return channel.Temporary(0, "Telegram does not answer: %v", b.clean(err))
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return channel.Temporary(0, "Telegram's answer was cut: %v", b.clean(err))
	}
	var in struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	bad := json.Unmarshal(raw, &in)
	if res.StatusCode >= 300 || (bad == nil && !in.OK) {
		return refused(res.StatusCode, in.Description, time.Duration(in.Parameters.RetryAfter)*time.Second)
	}
	if bad == nil && out != nil {
		bad = json.Unmarshal(in.Result, out)
	}
	if bad != nil {
		return channel.Temporary(0, "Telegram's answer is not the expected JSON")
	}
	return nil
}

// clean leaves out the address, which holds the token.
func (b *bot) clean(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	return errors.New(strings.ReplaceAll(err.Error(), b.token, "***"))
}

// refusal is an error that Telegram gave with its status.
type refusal struct {
	reason *channel.Error
	status int
}

func (r *refusal) Error() string { return r.reason.Message }
func (r *refusal) Unwrap() error { return r.reason }

func refused(status int, why string, after time.Duration) error {
	words := cmp.Or(why, "no reason given")
	switch {
	case status == http.StatusUnauthorized, status == http.StatusNotFound:
		// Someone may be replacing the token: the message waits rather than being lost.
		return &refusal{channel.Temporary(max(after, time.Minute), "token is refused: %s (Telegram error %d)", words, status), status}
	case status == http.StatusTooManyRequests, status == http.StatusConflict, status >= 500:
		return &refusal{channel.Temporary(after, "%s (Telegram error %d)", words, status), status}
	}
	return &refusal{channel.Errorf(channel.CodePlatform, "%s (Telegram error %d)", words, status), status}
}

func badRequest(err error) bool {
	var r *refusal
	return errors.As(err, &r) && r.status == http.StatusBadRequest
}

func badFormat(err error) bool {
	return badRequest(err) && strings.Contains(err.Error(), "parse entities")
}

// opening turns a refusal into words for whoever configures the bot.
func opening(err error) error {
	var r *refusal
	if !errors.As(err, &r) || r.status >= 500 || r.status == http.StatusTooManyRequests || r.status == http.StatusConflict {
		return err
	}
	return channel.Errorf(channel.CodeConfig, "%s", r.reason.Message)
}

func cut(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit-1]) + "…"
}
