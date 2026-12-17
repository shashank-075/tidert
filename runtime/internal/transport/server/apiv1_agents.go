package server

import (
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/go-chi/chi/v5"
	"golang.org/x/text/unicode/norm"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/publicapi"
)

type v1Agent struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Category    string         `json:"category,omitempty"`
	Kind        string         `json:"kind"`
	IconURL     string         `json:"icon_url,omitempty"`
	Owned       *bool          `json:"owned,omitempty"`
	Interface   map[string]any `json:"interface,omitempty"`
}

func v1AgentOf(a *appmgr.App, account string) v1Agent {
	kind := "chat"
	switch {
	case a.Background:
		kind = "background"
	case a.Channel:
		kind = "channel"
	}
	out := v1Agent{ID: a.AppID, Name: a.Name, Description: a.Description, Category: a.Category, Kind: kind}
	if a.Icon != "" {
		out.IconURL = "/v1/agents/" + url.PathEscape(a.AppID) + "/icon"
	}
	if account != "" {
		owned := a.OwnerUserID == account
		out.Owned = &owned
	}
	return out
}

func (d *Daemon) v1Me(w http.ResponseWriter, r *http.Request) {
	v1OK(w, http.StatusOK, d.v1MePayload(r))
}

func (d *Daemon) v1Agents(r *http.Request, ownedOnly bool) ([]v1Agent, *v1Reply) {
	p := v1PrincipalOf(r.Context())
	if p.Kind == v1Project {
		var out []v1Agent
		if d.appMgr == nil {
			return out, nil
		}
		for _, id := range publicapi.AgentsOf(p.Project) {
			if !v1AgentAllowed(r, id) {
				continue
			}
			a, err := d.appMgr.GetApp(r.Context(), id)
			if err != nil || a == nil || !a.Enabled {
				continue
			}
			out = append(out, v1AgentOf(a, ""))
		}
		return out, nil
	}
	q := url.Values{}
	if ownedOnly {
		q.Set("mine", "1")
	}
	x := d.v1Call(r, http.MethodGet, "/api/apps", q, nil)
	if x.Status != http.StatusOK {
		return nil, &x
	}
	var body struct {
		Apps []appmgr.App `json:"apps"`
	}
	if err := x.decode(&body); err != nil {
		return nil, &v1Reply{Status: http.StatusInternalServerError}
	}
	allowed, delegated := delegatedAgents(p.Claims)
	out := make([]v1Agent, 0, len(body.Apps))
	for i := range body.Apps {
		if body.Apps[i].Hidden || delegated && !allowed[body.Apps[i].AppID] {
			continue
		}
		out = append(out, v1AgentOf(&body.Apps[i], p.Account))
	}
	return out, nil
}

func (d *Daemon) v1ListAgents(w http.ResponseWriter, r *http.Request) {
	owned := r.URL.Query().Get("owned")
	if owned != "" && owned != "true" && owned != "false" {
		v1Invalid(w, r, "owned", "true or false")
		return
	}
	list, fail := d.v1Agents(r, owned == "true")
	if fail != nil {
		v1Relay(w, r, *fail)
		return
	}
	if list == nil {
		list = []v1Agent{}
	}
	v1OK(w, http.StatusOK, map[string]any{"data": list, "next_cursor": nil})
}

func (d *Daemon) v1GetAgent(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "agent")
	list, fail := d.v1Agents(r, false)
	if fail != nil {
		v1Relay(w, r, *fail)
		return
	}
	for _, a := range list {
		if a.ID == id {
			a.Interface = d.v1BuildAgentInterface(r.Context(), id)
			v1OK(w, http.StatusOK, a)
			return
		}
	}
	v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "agent_not_found", Message: "no agent with this id for this key"})
}

// v1Fold: lower case, no accents, single spaces, so "Admin_Lib", "admin_lib"
// and "Âdmin_lib" name the same agent.
func v1Fold(s string) string {
	var b strings.Builder
	space := false
	for _, r := range norm.NFD.String(strings.TrimSpace(s)) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func (d *Daemon) v1LookupAgent(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if strings.TrimSpace(name) == "" || len(name) > 200 {
		v1Invalid(w, r, "name", "1 to 200 characters")
		return
	}
	list, fail := d.v1Agents(r, false)
	if fail != nil {
		v1Relay(w, r, *fail)
		return
	}
	want := v1Fold(name)
	var found []v1Agent
	for _, a := range list {
		if v1Fold(a.Name) == want || v1Fold(a.ID) == want {
			found = append(found, a)
		}
	}
	switch len(found) {
	case 1:
		v1OK(w, http.StatusOK, found[0])
	case 0:
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "agent_not_found", Message: "no agent has this name"})
	default:
		ids := make([]string, len(found))
		for i, a := range found {
			ids[i] = a.ID
		}
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "agent_ambiguous", Message: "several agents have this name; use the id", Extra: map[string]any{"candidates": ids}})
	}
}
