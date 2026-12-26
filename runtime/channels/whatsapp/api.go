package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

const (
	maxButtons     = 3
	maxRows        = 10
	maxButtonTitle = 20
	maxButtonBody  = 1024
	maxRowTitle    = 24
	maxRowAbout    = 72
	maxCaption     = 1024
)

var client = &http.Client{Transport: &http.Transport{
	Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 64,
	IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: time.Minute,
}}

func (p *plugin) Send(ctx context.Context, in channel.SendParams) (channel.SendResult, error) {
	a, err := p.account(in.Instance)
	if err != nil {
		return channel.SendResult{}, err
	}
	var body map[string]any
	switch m := in.Message; {
	case m.Type == channel.MessageText:
		body = map[string]any{"type": "text", "text": map[string]any{"body": render(m.Text), "preview_url": false}}
	case m.Type == channel.MessageChoices && len(m.Choices) > 0 && len(m.Choices) <= maxRows:
		body = map[string]any{"type": "interactive", "interactive": a.choices(render(m.Text), m.Choices)}
	case m.Type == channel.MessageTemplate && m.Template != nil:
		if m.Template.Language == "" {
			return channel.SendResult{}, channel.Errorf(channel.CodeInvalidParams, "a WhatsApp template needs its language, for example en or fr")
		}
		body = map[string]any{"type": "template", "template": template(*m.Template)}
	case m.Type == channel.MessageFile && m.File != nil:
		if body, err = a.file(ctx, *m.File); err != nil {
			return channel.SendResult{}, err
		}
	default:
		return channel.SendResult{}, channel.Errorf(channel.CodeUnsupported, "WhatsApp does not send this %q", m.Type)
	}
	body["messaging_product"], body["recipient_type"] = "whatsapp", "individual"
	if isPhone(in.Target.ChatID) {
		body["to"] = in.Target.ChatID
	} else {
		body["recipient"] = in.Target.ChatID
	}
	var sent struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	if err := a.post(ctx, "/messages", body, &sent); err != nil {
		return channel.SendResult{}, err
	}
	if len(sent.Messages) == 0 {
		return channel.SendResult{}, nil
	}
	return channel.SendResult{MessageID: sent.Messages[0].ID}, nil
}

// template fills the variables of the body, in order.
func template(t channel.Template) map[string]any {
	out := map[string]any{"name": t.Name, "language": map[string]any{"code": t.Language}}
	if len(t.Params) > 0 {
		params := make([]map[string]any, len(t.Params))
		for i, p := range t.Params {
			params[i] = map[string]any{"type": "text", "text": p}
		}
		out["components"] = []map[string]any{{"type": "body", "parameters": params}}
	}
	return out
}

func isPhone(id string) bool { return id != "" && strings.Trim(id, "0123456789") == "" }

// choices are buttons when they fit, and a list otherwise: a list takes more of them, with longer labels and text.
func (a *account) choices(text string, all []channel.Choice) map[string]any {
	body := map[string]any{"text": text}
	fits := len(all) <= maxButtons && len([]rune(text)) <= maxButtonBody
	for _, c := range all {
		fits = fits && len([]rune(c.Label)) <= maxButtonTitle
	}
	if fits {
		buttons := make([]map[string]any, len(all))
		for i, c := range all {
			buttons[i] = map[string]any{"type": "reply", "reply": map[string]any{"id": c.ID, "title": c.Label}}
		}
		return map[string]any{"type": "button", "body": body, "action": map[string]any{"buttons": buttons}}
	}
	rows := make([]map[string]any, len(all))
	for i, c := range all {
		rows[i] = map[string]any{"id": c.ID, "title": cut(c.Label, maxRowTitle)}
		if len([]rune(c.Label)) > maxRowTitle {
			rows[i]["description"] = cut(c.Label, maxRowAbout)
		}
	}
	return map[string]any{"type": "list", "body": body, "action": map[string]any{"button": a.listButton, "sections": []map[string]any{{"rows": rows}}}}
}

func cut(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit-1]) + "…"
}

// kindOf is how WhatsApp shows a file. What it cannot show as such is sent as a document.
func kindOf(mime string, size int64) string {
	switch {
	case mime == oggOpus && size <= 16<<20:
		return "audio"
	case (mime == "image/jpeg" || mime == "image/png") && size <= 5<<20:
		return "image"
	case (mime == "video/mp4" || mime == "video/3gpp") && size <= 16<<20:
		return "video"
	case (mime == "audio/aac" || mime == "audio/amr" || mime == "audio/mpeg" || mime == "audio/mp4") && size <= 16<<20:
		return "audio"
	}
	return "document"
}

func (a *account) file(ctx context.Context, f channel.OutboundFile) (map[string]any, error) {
	content, err := os.Open(f.Path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = content.Close() }()
	info, err := content.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxFileBytes {
		return nil, channel.Errorf(channel.CodeTooLarge, "WhatsApp takes files of 100 MB at most")
	}
	mime, _, _ := strings.Cut(f.MIME, ";")
	if mime = strings.TrimSpace(mime); strings.HasPrefix(mime, "text/") {
		mime = "text/plain"
	}
	if mime == "audio/opus" || (mime == "audio/ogg" && isOpus(content)) {
		mime = oggOpus
	}
	id, err := a.upload(ctx, content, info.Size(), f.Name, mime)
	if err != nil {
		return nil, err
	}
	kind := kindOf(mime, info.Size())
	about := map[string]any{"id": id}
	if kind == "document" {
		about["filename"] = f.Name
	}
	if f.Caption != "" && kind != "audio" {
		about["caption"] = cut(render(f.Caption), maxCaption)
	}
	return map[string]any{"type": kind, kind: about}, nil
}

// oggOpus is the only audio in an Ogg file that WhatsApp plays.
const oggOpus = "audio/ogg; codecs=opus"

func isOpus(f io.ReaderAt) bool {
	head := make([]byte, 64)
	n, _ := f.ReadAt(head, 0)
	return bytes.Contains(head[:n], []byte("OpusHead"))
}

func (a *account) upload(ctx context.Context, content io.Reader, size int64, name, mime string) (string, error) {
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	_ = w.WriteField("messaging_product", "whatsapp")
	_ = w.WriteField("type", mime)
	head := textproto.MIMEHeader{}
	head.Set("Content-Disposition", multipart.FileContentDisposition("file", name))
	head.Set("Content-Type", mime)
	if _, err := w.CreatePart(head); err != nil {
		return "", err
	}
	start := bytes.Clone(form.Bytes())
	form.Reset()
	if err := w.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.api+"/"+a.phoneID+"/media", io.MultiReader(bytes.NewReader(start), content, &form))
	if err != nil {
		return "", err
	}
	req.ContentLength = int64(len(start)) + size + int64(form.Len())
	req.Header.Set("Content-Type", w.FormDataContentType())
	var out struct {
		ID string `json:"id"`
	}
	if err := a.do(req, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", channel.Temporary(0, "WhatsApp gave no id for the file")
	}
	return out.ID, nil
}

// Typing also marks the message as read. WhatsApp shows it for a message received, not for a chat.
func (p *plugin) Typing(ctx context.Context, in channel.TypingParams) error {
	a, err := p.account(in.Instance)
	if err != nil || in.Target.ReplyTo == "" {
		return err
	}
	return a.post(ctx, "/messages", map[string]any{
		"messaging_product": "whatsapp", "status": "read", "message_id": in.Target.ReplyTo,
		"typing_indicator": map[string]any{"type": "text"},
	}, nil)
}

func (p *plugin) FetchMedia(ctx context.Context, in channel.MediaFetchParams) (channel.Media, error) {
	a, err := p.account(in.Instance)
	if err != nil {
		return channel.Media{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.api+"/"+url.PathEscape(in.Ref)+"?phone_number_id="+a.phoneID, nil)
	if err != nil {
		return channel.Media{}, err
	}
	var about struct {
		URL  string      `json:"url"`
		MIME string      `json:"mime_type"`
		Size json.Number `json:"file_size"`
	}
	if err := a.do(req, &about); err != nil {
		return channel.Media{}, err
	}
	tooLarge := channel.Errorf(channel.CodeTooLarge, "the file is larger than %d bytes", in.MaxBytes)
	if size, err := about.Size.Int64(); err == nil && in.MaxBytes > 0 && size > in.MaxBytes {
		return channel.Media{}, tooLarge
	}
	// The access token goes with this request.
	if !a.anyHost && !metaHost(about.URL) {
		return channel.Media{}, channel.Errorf(channel.CodePlatform, "the file is not on one of Meta's hosts")
	}
	if req, err = http.NewRequestWithContext(ctx, http.MethodGet, about.URL, nil); err != nil {
		return channel.Media{}, channel.Errorf(channel.CodePlatform, "WhatsApp gave no valid address for the file")
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	res, err := client.Do(req)
	if err != nil {
		return channel.Media{}, channel.Temporary(0, "the file could not be downloaded: %v", cause(err))
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		// An address lives five minutes: a retry asks for a new one.
		return channel.Media{}, channel.Temporary(0, "the file could not be downloaded: WhatsApp answered %d", res.StatusCode)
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
		return channel.Media{}, channel.Temporary(0, "the file was cut: %v", err)
	case in.MaxBytes > 0 && size > in.MaxBytes:
		return channel.Media{}, tooLarge
	}
	return channel.Media{MIME: about.MIME, Size: size}, nil
}

func metaHost(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" {
		return false
	}
	for _, domain := range []string{"facebook.com", "fbsbx.com", "fbcdn.net", "whatsapp.net"} {
		if u.Hostname() == domain || strings.HasSuffix(u.Hostname(), "."+domain) {
			return true
		}
	}
	return false
}

func (a *account) post(ctx context.Context, path string, body, out any) error {
	return a.graph(ctx, http.MethodPost, "/"+a.phoneID+path, body, out)
}

func (a *account) graph(ctx context.Context, method, path string, body, out any) error {
	var sent io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		sent = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.api+path, sent)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return a.do(req, out)
}

func (a *account) do(req *http.Request, out any) error {
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	res, err := client.Do(req)
	if err != nil {
		return channel.Temporary(0, "WhatsApp does not answer: %v", cause(err))
	}
	defer func() { _ = res.Body.Close() }()
	a.checkVersion(res.Header)
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return channel.Temporary(0, "WhatsApp's answer was cut: %v", err)
	}
	if res.StatusCode >= 300 {
		return refused(res, raw)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return channel.Temporary(0, "WhatsApp's answer is not the expected JSON")
	}
	return nil
}

// owned checks that the token opens the number. Without it, whoever knows the id of a number could connect it and read
// what its customers write.
func (a *account) owned(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.api+"/"+a.phoneID+"?fields=id", nil)
	if err != nil {
		return err
	}
	var got struct {
		ID string `json:"id"`
	}
	if err := a.do(req, &got); err != nil {
		return err
	}
	if got.ID != a.phoneID {
		return channel.Errorf(channel.CodeConfig, "this access token does not open the number %s", a.phoneID)
	}
	return nil
}

var (
	versionForm = regexp.MustCompile(`^v[0-9]+\.[0-9]+$`)
	// versionsTold holds what checkVersion has already said: once for all the numbers.
	versionsTold sync.Map
)

// checkVersion says when Meta answers with another version than the one asked for. It does so without an error once a
// version has expired, about two years after its release, and answers may then have another shape.
func (a *account) checkVersion(answer http.Header) {
	used := answer.Get("Facebook-Api-Version")
	if used == "" || used == a.version {
		return
	}
	if _, told := versionsTold.LoadOrStore(a.version+" "+used, true); !told {
		log.Printf("instance %s: Meta answers with the version %s of its API and not with %s, which has expired or does not exist: set api_version", a.id, used, a.version)
	}
}

// cause leaves out the address, which names the number.
func cause(err error) error {
	if u, ok := err.(*url.Error); ok {
		return u.Err
	}
	return err
}

type apiError struct {
	Code    int    `json:"code"`
	Title   string `json:"title"`
	Message string `json:"message"`
	Data    struct {
		Details string `json:"details"`
	} `json:"error_data"`
}

func (e apiError) words() string {
	return fmt.Sprintf("%s (WhatsApp error %d)", cmp.Or(e.Data.Details, e.Message, e.Title, "no reason given"), e.Code)
}

// passing are the errors that Meta's documentation says to try again: limits reached and services that are down.
var passing = map[int]bool{4: true, 80007: true, 130429: true, 131000: true, 131016: true, 131056: true, 131057: true, 133004: true}

func refused(res *http.Response, raw []byte) error {
	var in struct {
		Error apiError `json:"error"`
	}
	_ = json.Unmarshal(raw, &in)
	seconds, _ := strconv.Atoi(res.Header.Get("Retry-After"))
	after := time.Duration(seconds) * time.Second
	switch {
	case in.Error.Code == 0 && res.StatusCode != http.StatusUnauthorized:
		if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests {
			return channel.Temporary(after, "WhatsApp answered %d", res.StatusCode)
		}
		return channel.Errorf(channel.CodePlatform, "WhatsApp refused: it answered %d", res.StatusCode)
	case in.Error.Code == 0, in.Error.Code == 190:
		// Someone may be replacing the token: the message waits rather than being lost.
		return channel.Temporary(max(after, time.Minute), "access_token is refused or has expired: %s", in.Error.words())
	case in.Error.Code == 131047:
		return channel.Errorf(channel.CodeClosed, "%s", in.Error.words())
	case passing[in.Error.Code], res.StatusCode >= 500, res.StatusCode == http.StatusTooManyRequests:
		return channel.Temporary(after, "%s", in.Error.words())
	}
	return channel.Errorf(channel.CodePlatform, "%s", in.Error.words())
}
