package service

import (
	"encoding/json"
	"errors"
	"github.com/tidert/tidert/runtime/internal/application/background/channelhost"
	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
	"io"
	"net/http"
	"strconv"
	"time"
)

const (
	linkCodeLasts    = 15 * time.Minute
	linkCodeLastsMax = 24 * time.Hour
)

func (s *Service) channelRoutes(m *http.ServeMux) {
	webhook := func(w http.ResponseWriter, r *http.Request) {
		s.plugins.ServeWebhook(w, r, r.PathValue("instance"), r.PathValue("path"))
	}
	m.HandleFunc("/channels/{instance}", webhook)
	m.HandleFunc("/channels/{instance}/{path...}", webhook)
	m.Handle("POST /ops/channels/refresh", withOpsAuth(s.cfg.OpsToken, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.plugins.Refresh()
		w.WriteHeader(http.StatusAccepted)
	})))
	const instance = "/ops/projects/{project}/channels/{instance}"
	for pattern, serve := range map[string]func(*http.Request) (any, error){
		"POST " + instance + "/link-codes":              s.newLinkCode,
		"GET " + instance + "/links":                    s.listLinks,
		"PUT " + instance + "/link":                     s.setLink,
		"GET " + instance + "/link":                     s.getLink,
		"POST " + instance + "/messages":                s.tell,
		"POST " + instance + "/turns":                   s.askTurn,
		"GET " + instance + "/messages":                 s.told,
		"DELETE " + instance + "/link":                  s.deleteLink,
		"PUT " + instance + "/pause":                    s.pause,
		"DELETE " + instance + "/pause":                 s.resume,
		"GET " + instance + "/accounts":                 s.listAccounts,
		"POST " + instance + "/connect-links":           s.connectLink,
		"PUT " + instance + "/accounts/{account}":       s.setAccount,
		"GET " + instance + "/accounts/{account}":       s.getAccount,
		"DELETE " + instance + "/accounts/{account}":    s.removeAccount,
		"DELETE /ops/projects/{project}/channels/users": s.forgetUser,
	} {
		m.Handle(pattern, withOpsAuth(s.cfg.OpsToken, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			out, err := serve(r)
			switch {
			case errors.Is(err, channelhost.ErrNoLink), errors.Is(err, channelhost.ErrNoInstance), errors.Is(err, channelhost.ErrNoMessage):
				http.Error(w, err.Error(), http.StatusNotFound)
			case errors.Is(err, channelhost.ErrNoAccount), errors.Is(err, channelhost.ErrNoAccounts):
				http.Error(w, err.Error(), http.StatusNotFound)
			case errors.Is(err, channelhost.ErrAccountRefused), errors.Is(err, channelhost.ErrAccountName):
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			case errors.Is(err, channelhost.ErrNoAddress):
				http.Error(w, err.Error(), http.StatusNotImplemented)
			case errors.Is(err, cq.ErrAccountTaken):
				http.Error(w, err.Error(), http.StatusConflict)
			case errors.Is(err, channelhost.ErrSenderID):
				http.Error(w, err.Error(), http.StatusBadRequest)
			case errors.Is(err, channelhost.ErrFileRefused), errors.Is(err, channelhost.ErrTemplateRefused), errors.Is(err, channelhost.ErrContextTooLarge):
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			case errors.Is(err, channelhost.ErrSeveralSenders), errors.Is(err, channelhost.ErrAskOpen), errors.Is(err, channelhost.ErrPaused):
				http.Error(w, err.Error(), http.StatusConflict)
			case err != nil:
				s.log.Warn("background: channels", "err", err.Error())
				http.Error(w, "try again", http.StatusServiceUnavailable)
			default:
				writeJSON(w, out)
			}
		})))
	}
}

type link struct {
	Sender       string          `json:"sender"`
	User         string          `json:"user"`
	Conversation string          `json:"conversation,omitempty"`
	Context      json.RawMessage `json:"context,omitempty"`
	Paused       bool            `json:"paused"`
	PausedUntil  *time.Time      `json:"paused_until,omitempty"`
}

func linkOf(l cq.Link) link {
	out := link{Sender: l.Sender, User: l.UserID, Conversation: l.Conversation, Context: l.Context, Paused: l.PausedUntil.After(time.Now())}
	if out.Paused && l.PausedUntil.Before(channelhost.Forever) {
		out.PausedUntil = &l.PausedUntil
	}
	return out
}

// pause lasts the seconds given, or until the agent is resumed.
func (s *Service) pause(r *http.Request) (any, error) {
	until := channelhost.Forever
	if n, _ := strconv.ParseInt(r.URL.Query().Get("seconds"), 10, 64); n > 0 {
		until = time.Now().UTC().Add(time.Duration(n) * time.Second)
	}
	return found(s.plugins.Pause(r.Context(), r.PathValue("project"), r.PathValue("instance"), r.URL.Query().Get("sender"), until))
}

func (s *Service) resume(r *http.Request) (any, error) {
	return found(s.plugins.Resume(r.Context(), r.PathValue("project"), r.PathValue("instance"), r.URL.Query().Get("sender")))
}

// aboutSender reads the context of a link from the body. nil when the caller gave none.
func aboutSender(r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<16))
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	return raw, nil
}

func (s *Service) newLinkCode(r *http.Request) (any, error) {
	about, err := aboutSender(r)
	if err != nil {
		return nil, err
	}
	lasts := linkCodeLasts
	if n, _ := strconv.Atoi(r.URL.Query().Get("ttl")); n > 0 {
		lasts = min(time.Duration(n)*time.Second, linkCodeLastsMax)
	}
	code, err := s.plugins.NewCode(r.Context(), r.PathValue("project"), r.PathValue("instance"), r.URL.Query().Get("user"), about, lasts)
	return map[string]any{"code": code, "expires_in": int(lasts.Seconds())}, err
}

func (s *Service) setLink(r *http.Request) (any, error) {
	about, err := aboutSender(r)
	if err != nil {
		return nil, err
	}
	return found(s.plugins.SetLink(r.Context(), r.PathValue("project"), r.PathValue("instance"), r.URL.Query().Get("sender"), r.URL.Query().Get("user"), about))
}

func (s *Service) getLink(r *http.Request) (any, error) {
	return found(s.plugins.Link(r.Context(), r.PathValue("project"), r.PathValue("instance"), r.URL.Query().Get("sender")))
}

func found(l *cq.Link, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	if l == nil {
		return nil, channelhost.ErrNoLink
	}
	return linkOf(*l), nil
}

func (s *Service) listLinks(r *http.Request) (any, error) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	limit = min(max(limit, 1), 100)
	links, err := s.plugins.Links(r.Context(), r.PathValue("project"), r.PathValue("instance"), q.Get("user"), q.Get("cursor"), limit+1)
	if err != nil {
		return nil, err
	}
	next := ""
	if len(links) > limit {
		links = links[:limit]
		next = links[limit-1].Sender
	}
	data := make([]link, len(links))
	for i, l := range links {
		data[i] = linkOf(l)
	}
	return map[string]any{"data": data, "next_cursor": next}, nil
}

func (s *Service) deleteLink(r *http.Request) (any, error) {
	return map[string]any{"deleted": true}, s.plugins.DeleteLink(r.Context(), r.PathValue("project"), r.PathValue("instance"), r.URL.Query().Get("sender"))
}

func (s *Service) forgetUser(r *http.Request) (any, error) {
	return map[string]any{"deleted": true}, s.plugins.ForgetUser(r.Context(), r.PathValue("project"), r.URL.Query().Get("user"))
}

func (s *Service) setAccount(r *http.Request) (any, error) {
	var in struct {
		User     string         `json:"user"`
		Settings map[string]any `json:"settings"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	// A platform's id is longer than what a float holds exactly.
	dec.UseNumber()
	if err := dec.Decode(&in); err != nil {
		return nil, err
	}
	return s.plugins.SetAccount(r.Context(), r.PathValue("project"), r.PathValue("instance"), r.PathValue("account"), in.User, in.Settings)
}

func (s *Service) connectLink(r *http.Request) (any, error) {
	var in struct {
		Account string `json:"account"`
		User    string `json:"user"`
		Return  string `json:"return_url"`
		TTL     int    `json:"ttl"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		return nil, err
	}
	lasts := time.Duration(in.TTL) * time.Second
	if lasts <= 0 || lasts > linkCodeLastsMax {
		lasts = linkCodeLasts
	}
	to, err := s.plugins.ConnectLink(r.Context(), r.PathValue("project"), r.PathValue("instance"), in.Account, in.User, in.Return, lasts)
	return map[string]any{"url": to, "expires_in": int(lasts.Seconds())}, err
}

func (s *Service) getAccount(r *http.Request) (any, error) {
	return s.plugins.Account(r.Context(), r.PathValue("project"), r.PathValue("instance"), r.PathValue("account"))
}

func (s *Service) removeAccount(r *http.Request) (any, error) {
	return map[string]any{"deleted": true}, s.plugins.RemoveAccount(r.Context(), r.PathValue("project"), r.PathValue("instance"), r.PathValue("account"))
}

func (s *Service) listAccounts(r *http.Request) (any, error) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	limit = min(max(limit, 1), 100)
	data, err := s.plugins.Accounts(r.Context(), r.PathValue("project"), r.PathValue("instance"), q.Get("user"), q.Get("cursor"), limit+1)
	if err != nil {
		return nil, err
	}
	next := ""
	if len(data) > limit {
		data = data[:limit]
		next = data[limit-1].Name
	}
	return map[string]any{"data": data, "next_cursor": next}, nil
}

type toldMessage struct {
	ID     string                `json:"id"`
	Sender string                `json:"sender"`
	Status channelhost.TellState `json:"status"`
	Error  string                `json:"error,omitempty"`
}

func showTold(t *channelhost.Told, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	return toldMessage{ID: t.ID, Sender: t.Sender, Status: t.State, Error: t.Reason}, nil
}

func (s *Service) tell(r *http.Request) (any, error) {
	var in struct {
		Text     string                   `json:"text"`
		Files    []channelhost.Attachment `json:"files"`
		Template *channel.Template        `json:"template"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		return nil, err
	}
	q := r.URL.Query()
	return showTold(s.plugins.Tell(r.Context(), r.PathValue("project"), r.PathValue("instance"), q.Get("sender"), q.Get("user"), channelhost.Tell{ID: q.Get("id"), Text: in.Text, Files: in.Files, Template: in.Template}))
}

func (s *Service) askTurn(r *http.Request) (any, error) {
	var in struct {
		Text     string            `json:"text"`
		Context  map[string]any    `json:"context"`
		New      bool              `json:"new"`
		Template *channel.Template `json:"template"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		return nil, err
	}
	q := r.URL.Query()
	id := q.Get("id")
	sender, err := s.plugins.Ask(r.Context(), r.PathValue("project"), r.PathValue("instance"), q.Get("sender"), q.Get("user"), channelhost.AskedTurn{ID: id, Text: in.Text, Context: in.Context, New: in.New, Template: in.Template})
	if err != nil {
		return nil, err
	}
	return map[string]string{"id": id, "sender": sender}, nil
}

func (s *Service) told(r *http.Request) (any, error) {
	return showTold(s.plugins.Told(r.Context(), r.PathValue("project"), r.PathValue("instance"), r.URL.Query().Get("id")))
}
