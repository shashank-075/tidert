package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	bgchannels "github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// Who writes on a channel: the links between a platform's senders and the users of a project. Project keys only. The
// background service holds the links and checks that the channel acts for this project.

const (
	v1MaxSender       = 191
	v1MaxLinkCodeLife = 24 * time.Hour
)

var channelOpsClient = &http.Client{Timeout: 15 * time.Second}

// channelOps calls the background service about the channels of a project.
func (d *Daemon) channelOps(ctx context.Context, method, project, path string, q url.Values, body []byte) (int, []byte, error) {
	at := strings.TrimRight(d.cfg.Background.OpsURL, "/") + "/ops/projects/" + url.PathEscape(project) + "/channels/" + path + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, method, at, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	if tok := d.backgroundOpsToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := channelOpsClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, answer, err
}

func (d *Daemon) backgroundOpsToken() string {
	if tok := strings.TrimSpace(d.cfg.Background.OpsToken); tok != "" {
		return tok
	}
	return strings.TrimSpace(os.Getenv("TIDE_BG_OPS_TOKEN"))
}

func (d *Daemon) channelPluginsOn() bool {
	return d.cfg != nil && d.cfg.Background.OpsURL != "" && bgchannels.Plugins.Enabled()
}

// v1ChannelCall asks the background service about a channel and sends what it answers. It returns false when the
// service refused, for the route to say why.
func (d *Daemon) v1ChannelCall(w http.ResponseWriter, r *http.Request, p *v1Principal, method, path string, q url.Values, sent any) (status int, refusal string, done bool) {
	if !d.channelPluginsOn() {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "channel_not_found", Message: "channel plugins are not turned on in this runtime"})
		return 0, "", true
	}
	var payload []byte
	if sent != nil {
		payload, _ = json.Marshal(sent)
	}
	status, body, err := d.channelOps(r.Context(), method, p.Project.ID, url.PathEscape(v1PathValue(r, "channel"))+"/"+path, q, payload)
	if err != nil {
		d.logger.Warn("channels: the background service does not answer", slog.String("err", err.Error()))
		v1ChannelsDown(w, r)
		return 0, "", true
	}
	if status == http.StatusOK {
		v1OK(w, http.StatusOK, json.RawMessage(body))
		return 0, "", true
	}
	return status, strings.TrimSpace(string(body)), false
}

func v1ChannelsDown(w http.ResponseWriter, r *http.Request) {
	v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "the channels are not available now", RetryAfter: 2})
}

func v1NoChannel(w http.ResponseWriter, r *http.Request) {
	v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "channel_not_found", Message: "no channel with this id acts for this project; its id is <agent>.<provider>"})
}

func (d *Daemon) v1ChannelOp(w http.ResponseWriter, r *http.Request, p *v1Principal, method, path string, q url.Values, sent any) {
	status, refusal, done := d.v1ChannelCall(w, r, p, method, path, q, sent)
	if done {
		return
	}
	switch {
	case status == http.StatusNotFound && strings.Contains(refusal, "not linked"):
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "link_not_found", Message: "this sender is not linked to a user"})
	case status == http.StatusNotFound && strings.Contains(refusal, "no such message"):
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "message_not_found", Message: "no message with this id was sent on this channel, or it is too old"})
	case status == http.StatusBadRequest && strings.Contains(refusal, "country code"):
		v1Invalid(w, r, "sender", refusal)
	case status == http.StatusUnprocessableEntity && strings.Contains(refusal, "16 KB"):
		v1Invalid(w, r, "context", "with the link's context, at most 16 KB of JSON")
	case status == http.StatusUnprocessableEntity && strings.Contains(refusal, "template"):
		v1Invalid(w, r, "template", "this channel has no template messages")
	case status == http.StatusUnprocessableEntity:
		v1Invalid(w, r, "attachments", "this channel sends no file, or not one of this size")
	case status == http.StatusConflict && strings.Contains(refusal, "answer first"):
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "answer_pending", Message: "the agent waits for this person's answer: ask again once they have given it"})
	case status == http.StatusConflict && strings.Contains(refusal, "paused"):
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "agent_paused", Message: "a human answers this person: resume the agent first"})
	case status == http.StatusConflict:
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "several_senders", Message: "this user has several senders on this channel: name one with sender"})
	case status == http.StatusNotFound:
		v1NoChannel(w, r)
	default:
		v1ChannelsDown(w, r)
	}
}

// v1PathValue reads a value of the path that may hold escaped characters.
func v1PathValue(r *http.Request, name string) string {
	v := chi.URLParam(r, name)
	if r.URL.RawPath != "" {
		if plain, err := url.PathUnescape(v); err == nil {
			return plain
		}
	}
	return v
}

func v1Sender(w http.ResponseWriter, r *http.Request) (string, bool) {
	sender := v1PathValue(r, "sender")
	if sender == "" || len(sender) > v1MaxSender {
		v1Invalid(w, r, "sender", "1 to 191 characters: the id the platform gives to the person")
		return "", false
	}
	return sender, true
}

func v1LinkedUser(w http.ResponseWriter, r *http.Request, user string) bool {
	if !publicapi.ValidExternalID(user) {
		v1Invalid(w, r, "user", "1 to 128 characters among letters, digits and . _ : @ + -")
		return false
	}
	return true
}

// v1About is the context to send, or nothing when the caller gave none.
func v1About(c map[string]any) any {
	if c == nil {
		return nil
	}
	return c
}

func (d *Daemon) v1PutChannelLink(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	sender, ok := v1Sender(w, r)
	if !ok {
		return
	}
	var in struct {
		User    string         `json:"user"`
		Context map[string]any `json:"context"`
	}
	if !v1Decode(w, r, &in) || !v1LinkedUser(w, r, in.User) || !v1Context(w, r, in.Context) {
		return
	}
	d.v1ChannelOp(w, r, p, http.MethodPut, "link", url.Values{"sender": {sender}, "user": {in.User}}, v1About(in.Context))
}

func (d *Daemon) v1ChannelLink(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	if sender, ok := v1Sender(w, r); ok {
		d.v1ChannelOp(w, r, p, r.Method, "link", url.Values{"sender": {sender}}, nil)
	}
}

// v1MaxPause keeps a pause within what a time can hold. A longer one is a pause without an end.
const v1MaxPause = 366 * 24 * 60 * 60

// v1PauseOnChannel leaves a person to a human, or gives them back to the agent.
func (d *Daemon) v1PauseOnChannel(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	sender, ok := v1Sender(w, r)
	if !ok {
		return
	}
	q := url.Values{"sender": {sender}}
	if r.Method == http.MethodPut {
		var in struct {
			Seconds *int `json:"seconds"`
		}
		if !v1Decode(w, r, &in) {
			return
		}
		if in.Seconds != nil {
			if *in.Seconds < 1 || *in.Seconds > v1MaxPause {
				v1Invalid(w, r, "seconds", "1 to 31622400, or absent for a pause without an end")
				return
			}
			q.Set("seconds", strconv.Itoa(*in.Seconds))
		}
	}
	d.v1ChannelOp(w, r, p, r.Method, "pause", q, nil)
}

func (d *Daemon) v1ChannelLinks(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	in := r.URL.Query()
	limit := 50
	if v := in.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			v1Invalid(w, r, "limit", "1 to 100")
			return
		}
		limit = n
	}
	d.v1ChannelOp(w, r, p, http.MethodGet, "links", url.Values{"user": {in.Get("user")}, "cursor": {in.Get("cursor")}, "limit": {strconv.Itoa(limit)}}, nil)
}

func (d *Daemon) v1ChannelLinkCode(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	var in struct {
		User    string         `json:"user"`
		TTL     int            `json:"ttl"`
		Context map[string]any `json:"context"`
	}
	if !v1Decode(w, r, &in) || !v1LinkedUser(w, r, in.User) || !v1Context(w, r, in.Context) {
		return
	}
	if in.TTL < 0 || in.TTL > int(v1MaxLinkCodeLife.Seconds()) {
		v1Invalid(w, r, "ttl", "at most 86400 seconds")
		return
	}
	d.v1ChannelOp(w, r, p, http.MethodPost, "link-codes", url.Values{"user": {in.User}, "ttl": {strconv.Itoa(in.TTL)}}, v1About(in.Context))
}

// v1TellOnChannel sends a message the person did not ask for: a reminder, a result.
func (d *Daemon) v1TellOnChannel(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	var in struct {
		User     string            `json:"user"`
		Sender   string            `json:"sender"`
		Text     string            `json:"text"`
		ID       string            `json:"client_message_id"`
		Files    []v1Attachment    `json:"attachments"`
		Template *channel.Template `json:"template"`
	}
	if !v1Decode(w, r, &in) || !v1Addressee(w, r, in.User, in.Sender) || !v1TemplateNamed(w, r, in.Template) || !v1ClientID(w, r, in.ID) {
		return
	}
	switch {
	case strings.TrimSpace(in.Text) == "" && len(in.Files) == 0 && in.Template == nil:
		v1Invalid(w, r, "text", "give a text, attachments or a template")
		return
	case len(in.Text) > v1MaxContent:
		v1Invalid(w, r, "text", "at most 100000 characters")
		return
	}
	refs, ok := d.v1Attachments(w, r, in.Files)
	if !ok {
		return
	}
	files := make([]map[string]any, len(refs))
	for i, f := range refs {
		if f.Name == "" {
			v1Invalid(w, r, "attachments", "each file needs a name: the person sees it")
			return
		}
		files[i] = map[string]any{"hash": f.Hash, "mime": f.Mime, "size": f.Size, "name": f.Name, "grant": d.fileGrant(p.Project.ID, f.Hash, time.Now().Add(fileGrantLasts))}
	}
	if in.ID == "" {
		in.ID = "msg_" + uuid.NewString()
	}
	d.v1ChannelOp(w, r, p, http.MethodPost, "messages", url.Values{"user": {in.User}, "sender": {in.Sender}, "id": {in.ID}}, map[string]any{"text": in.Text, "files": files, "template": in.Template})
}

// v1AskOnChannel has the agent work for a person who is not writing: a routine, or the rest of a task.
func (d *Daemon) v1AskOnChannel(w http.ResponseWriter, r *http.Request) {
	p := v1ProjectOnly(w, r)
	if p == nil {
		return
	}
	var in struct {
		User    string         `json:"user"`
		Sender  string         `json:"sender"`
		Text    string         `json:"text"`
		ID      string         `json:"client_message_id"`
		Context map[string]any `json:"context"`
		// Conversation is "new" to run the turn apart from the person's conversation.
		Conversation string            `json:"conversation"`
		Template     *channel.Template `json:"template"`
	}
	if !v1Decode(w, r, &in) || !v1Addressee(w, r, in.User, in.Sender) || !v1TemplateNamed(w, r, in.Template) || !v1ClientID(w, r, in.ID) || !v1Context(w, r, in.Context) {
		return
	}
	switch {
	case strings.TrimSpace(in.Text) == "":
		v1Invalid(w, r, "text", "say what the agent must do")
		return
	case in.Conversation != "" && in.Conversation != "new":
		v1Invalid(w, r, "conversation", "omit or set to new")
		return
	case len(in.Text) > v1MaxContent:
		v1Invalid(w, r, "text", "at most 100000 characters")
		return
	}
	if in.ID == "" {
		in.ID = "turn_" + uuid.NewString()
	}
	d.v1ChannelOp(w, r, p, http.MethodPost, "turns", url.Values{"user": {in.User}, "sender": {in.Sender}, "id": {in.ID}}, map[string]any{"text": in.Text, "context": in.Context, "new": in.Conversation == "new", "template": in.Template})
}

// v1Addressee checks that a request names one person, by their user or their sender.
func v1Addressee(w http.ResponseWriter, r *http.Request, user, sender string) bool {
	switch {
	case (user == "") == (sender == ""):
		v1Invalid(w, r, "user", "give a user or a sender, not both")
		return false
	case user != "":
		return v1LinkedUser(w, r, user)
	case len(sender) > v1MaxSender:
		v1Invalid(w, r, "sender", "at most 191 characters")
		return false
	}
	return true
}

func v1TemplateNamed(w http.ResponseWriter, r *http.Request, t *channel.Template) bool {
	if t != nil && (t.Name == "" || len(t.Name) > 512) {
		v1Invalid(w, r, "template", "it needs a name of at most 512 characters")
		return false
	}
	return true
}

func v1ClientID(w http.ResponseWriter, r *http.Request, id string) bool {
	if id != "" && !v1ClientIDRe.MatchString(id) {
		v1Invalid(w, r, "client_message_id", "1 to 128 visible ASCII characters")
		return false
	}
	return true
}

func (d *Daemon) v1ChannelMessage(w http.ResponseWriter, r *http.Request) {
	if p := v1ProjectOnly(w, r); p != nil {
		d.v1ChannelOp(w, r, p, http.MethodGet, "messages", url.Values{"id": {v1PathValue(r, "message")}}, nil)
	}
}

// forgetChannelUser removes the links of a deleted user: a message from their phone must not bring the user back.
func (d *Daemon) forgetChannelUser(ctx context.Context, project, user string) error {
	if !d.channelPluginsOn() {
		return nil
	}
	status, _, err := d.channelOps(ctx, http.MethodDelete, project, "users", url.Values{"user": {user}}, nil)
	if err == nil && status != http.StatusOK {
		err = &channelOpsError{status}
	}
	return err
}

type channelOpsError struct{ status int }

func (e *channelOpsError) Error() string {
	return "the background service answered " + strconv.Itoa(e.status)
}
