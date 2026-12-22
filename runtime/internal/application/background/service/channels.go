package service

import (
	"encoding/json"
	"errors"
	"github.com/tidert/tidert/runtime/internal/application/background/channelhost"
	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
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
		"DELETE " + instance + "/link":                  s.deleteLink,
		"DELETE /ops/projects/{project}/channels/users": s.forgetUser,
	} {
		m.Handle(pattern, withOpsAuth(s.cfg.OpsToken, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			out, err := serve(r)
			switch {
			case errors.Is(err, errNoLink), errors.Is(err, channelhost.ErrNoInstance):
				http.Error(w, err.Error(), http.StatusNotFound)
			case err != nil:
				s.log.Warn("background: channel links", "err", err.Error())
				http.Error(w, "try again", http.StatusServiceUnavailable)
			default:
				writeJSON(w, out)
			}
		})))
	}
}

var errNoLink = errors.New("this sender is not linked")

type link struct {
	Sender       string          `json:"sender"`
	User         string          `json:"user"`
	Conversation string          `json:"conversation,omitempty"`
	Context      json.RawMessage `json:"context,omitempty"`
}

func linkOf(l cq.Link) link {
	return link{Sender: l.Sender, User: l.UserID, Conversation: l.Conversation, Context: l.Context}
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
		return nil, errNoLink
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
