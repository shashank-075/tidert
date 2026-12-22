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

	bgchannels "github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/application/publicapi"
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

func (d *Daemon) v1ChannelOp(w http.ResponseWriter, r *http.Request, p *v1Principal, method, path string, q url.Values, about map[string]any) {
	if !d.channelPluginsOn() {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "channel_not_found", Message: "channel plugins are not turned on in this runtime"})
		return
	}
	if !v1Context(w, r, about) {
		return
	}
	var sent []byte
	if about != nil {
		sent, _ = json.Marshal(about)
	}
	status, body, err := d.channelOps(r.Context(), method, p.Project.ID, url.PathEscape(chi.URLParam(r, "channel"))+"/"+path, q, sent)
	switch {
	case err == nil && status == http.StatusOK:
		v1OK(w, http.StatusOK, json.RawMessage(body))
	case err == nil && status == http.StatusNotFound && strings.Contains(string(body), "not linked"):
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "link_not_found", Message: "this sender is not linked to a user"})
	case err == nil && status == http.StatusNotFound:
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "channel_not_found", Message: "no channel with this id acts for this project; its id is <agent>.<provider>"})
	default:
		if err != nil {
			d.logger.Warn("channels: the background service does not answer", slog.String("err", err.Error()))
		}
		v1Fail(w, r, v1Problem{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "the channels are not available now", RetryAfter: 2})
	}
}

func v1Sender(w http.ResponseWriter, r *http.Request) (string, bool) {
	sender := chi.URLParam(r, "sender")
	if r.URL.RawPath != "" {
		if plain, err := url.PathUnescape(sender); err == nil {
			sender = plain
		}
	}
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
	if !v1Decode(w, r, &in) || !v1LinkedUser(w, r, in.User) {
		return
	}
	d.v1ChannelOp(w, r, p, http.MethodPut, "link", url.Values{"sender": {sender}, "user": {in.User}}, in.Context)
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
	if !v1Decode(w, r, &in) || !v1LinkedUser(w, r, in.User) {
		return
	}
	if in.TTL < 0 || in.TTL > int(v1MaxLinkCodeLife.Seconds()) {
		v1Invalid(w, r, "ttl", "at most 86400 seconds")
		return
	}
	d.v1ChannelOp(w, r, p, http.MethodPost, "link-codes", url.Values{"user": {in.User}, "ttl": {strconv.Itoa(in.TTL)}}, in.Context)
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
