package server

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/publicapi"
	"github.com/tidert/tidert/runtime/internal/application/userskills"
)

type v1Skill struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	Instructions string `json:"instructions,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
	UpdatedAt    string `json:"updated_at"`
}

func v1SkillOf(sk userskills.Skill) v1Skill {
	return v1Skill{Name: sk.Name, Description: sk.Description, Instructions: sk.Instructions, CreatedAt: v1Time(sk.CreatedAt), UpdatedAt: v1Time(sk.UpdatedAt)}
}

// v1SkillOwner is whose skills the call is about: the user a project acts for,
// or the calling account. The agent must be one the caller may talk to and
// allow user skills.
func (d *Daemon) v1SkillOwner(w http.ResponseWriter, r *http.Request) (user, agent string, ok bool) {
	p := v1PrincipalOf(r.Context())
	switch {
	case p.User != nil:
		user = publicapi.EndUserPrincipal(p.User)
	case p.Kind == v1Account:
		user = p.Account
	default:
		v1Fail(w, r, v1Problem{Status: http.StatusUnprocessableEntity, Code: "invalid_request", Message: v1UserHeader + ": say whose skills these are", Fields: map[string]string{v1UserHeader: "required"}})
		return "", "", false
	}
	agent = chi.URLParam(r, "agent")
	list, fail := d.v1Agents(r, false)
	if fail != nil {
		v1Relay(w, r, *fail)
		return "", "", false
	}
	known := false
	for _, a := range list {
		known = known || a.ID == agent
	}
	if !known {
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "agent_not_found", Message: "no agent with this id for this key"})
		return "", "", false
	}
	if allow, _ := d.appDevSkills(r.Context(), agent); !allow {
		v1Fail(w, r, v1Problem{Status: http.StatusForbidden, Code: "user_skills_disabled", Message: "this agent does not allow user skills; its app must set dev.allow_user_skills: true"})
		return "", "", false
	}
	return user, agent, true
}

func v1SkillFail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, userskills.ErrNotFound):
		v1Fail(w, r, v1Problem{Status: http.StatusNotFound, Code: "skill_not_found", Message: "the user has no skill with this name"})
	case errors.Is(err, userskills.ErrNameConflict):
		v1Fail(w, r, v1Problem{Status: http.StatusConflict, Code: "skill_conflict", Message: "another call is writing this skill; send it again", Retryable: true})
	case errors.Is(err, userskills.ErrInvalidName):
		v1Invalid(w, r, "skill", "1 to 64 characters among a-z, 0-9 and -, starting with a letter or a digit")
	case errors.Is(err, userskills.ErrDescription):
		v1Invalid(w, r, "description", "at most 300 characters")
	case errors.Is(err, userskills.ErrInstructions):
		v1Invalid(w, r, "instructions", "required")
	default:
		slog.Error("api v1: skills", "trace", v1TraceOf(r.Context()), "err", err)
		v1Fail(w, r, v1Problem{Status: http.StatusInternalServerError})
	}
}

func (d *Daemon) v1ListSkills(w http.ResponseWriter, r *http.Request) {
	user, agent, ok := d.v1SkillOwner(w, r)
	if !ok {
		return
	}
	out := []v1Skill{}
	for _, sk := range d.userSkills.Summaries(user, agent) {
		out = append(out, v1Skill{Name: sk.Name, Description: sk.Description, UpdatedAt: v1Time(sk.UpdatedAt)})
	}
	v1OK(w, http.StatusOK, map[string]any{"data": out, "next_cursor": nil})
}

func (d *Daemon) v1GetSkill(w http.ResponseWriter, r *http.Request) {
	user, agent, ok := d.v1SkillOwner(w, r)
	if !ok {
		return
	}
	sk, found, err := d.userSkills.GetByName(r.Context(), user, agent, chi.URLParam(r, "skill"))
	if err == nil && !found {
		err = userskills.ErrNotFound
	}
	if err != nil {
		v1SkillFail(w, r, err)
		return
	}
	v1OK(w, http.StatusOK, v1SkillOf(sk))
}

// v1PutSkill creates the skill or replaces it, so the same call sent twice
// leaves one skill.
func (d *Daemon) v1PutSkill(w http.ResponseWriter, r *http.Request) {
	user, agent, ok := d.v1SkillOwner(w, r)
	if !ok {
		return
	}
	var in struct {
		Description  string `json:"description"`
		Instructions string `json:"instructions"`
	}
	if !v1Decode(w, r, &in) {
		return
	}
	// The agent chooses a skill by its description: without one it would never know when to load it.
	if strings.TrimSpace(in.Description) == "" {
		v1Invalid(w, r, "description", "required: say when the agent must use this skill")
		return
	}
	sk, created, err := d.userSkills.Put(r.Context(), user, agent, chi.URLParam(r, "skill"), in.Description, in.Instructions)
	if err != nil {
		v1SkillFail(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	v1OK(w, status, v1SkillOf(sk))
}

func (d *Daemon) v1DeleteSkill(w http.ResponseWriter, r *http.Request) {
	user, agent, ok := d.v1SkillOwner(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "skill")
	if err := d.userSkills.DeleteByName(r.Context(), user, agent, name); err != nil {
		v1SkillFail(w, r, err)
		return
	}
	v1OK(w, http.StatusOK, map[string]any{"name": strings.ToLower(name), "deleted": true})
}
