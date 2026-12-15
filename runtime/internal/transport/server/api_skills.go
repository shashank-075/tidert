package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/userskills"
)

func (d *Daemon) appDevSkills(ctx context.Context, appID string) (bool, []map[string]string) {
	if d.appMgr == nil {
		return false, nil
	}
	rt, err := d.appMgr.Get(ctx, appID)
	if err != nil || rt == nil || rt.Definition == nil || rt.Definition.Dev == nil {
		return false, nil
	}
	dev := rt.Definition.Dev
	out := make([]map[string]string, 0, len(dev.Skills))
	for _, sk := range dev.Skills {
		if sk.Command == "" {
			continue
		}
		out = append(out, map[string]string{
			"command":     sk.Command,
			"description": sk.Description,
		})
	}
	return dev.AllowUserSkills, out
}

func (d *Daemon) listSkills(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	userID := userIDOf(r.Context())
	allow, appSkills := d.appDevSkills(r.Context(), appID)
	items, err := d.userSkills.List(r.Context(), userID, appID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "list_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"app_skills":        appSkills,
		"user_skills":       items,
		"allow_user_skills": allow,
	})
}

func (d *Daemon) createSkill(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	userID := userIDOf(r.Context())
	if allow, _ := d.appDevSkills(r.Context(), appID); !allow {
		writeError(w, http.StatusForbidden, "user_skills_disabled",
			"this app does not allow user-authored skills (set dev.allow_user_skills: true)")
		return
	}
	var req struct {
		Name         string `json:"name"`
		Description  string `json:"description"`
		Instructions string `json:"instructions"`
	}
	if err := readJSONLenient(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	sk, err := d.userSkills.Create(r.Context(), userID, appID, req.Name, req.Description, req.Instructions)
	if err != nil {
		writeSkillError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"skill": sk})
}

func (d *Daemon) updateSkill(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	skillID := chi.URLParam(r, "skill_id")
	userID := userIDOf(r.Context())
	if allow, _ := d.appDevSkills(r.Context(), appID); !allow {
		writeError(w, http.StatusForbidden, "user_skills_disabled",
			"this app does not allow user-authored skills (set dev.allow_user_skills: true)")
		return
	}
	var req struct {
		Name         *string `json:"name"`
		Description  *string `json:"description"`
		Instructions *string `json:"instructions"`
	}
	if err := readJSONLenient(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	sk, err := d.userSkills.Update(r.Context(), userID, appID, skillID, req.Name, req.Description, req.Instructions)
	if err != nil {
		writeSkillError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"skill": sk})
}

func (d *Daemon) deleteSkill(w http.ResponseWriter, r *http.Request) {
	appID := chi.URLParam(r, "app_id")
	skillID := chi.URLParam(r, "skill_id")
	userID := userIDOf(r.Context())
	if err := d.userSkills.Delete(r.Context(), userID, appID, skillID); err != nil {
		writeSkillError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func writeSkillError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, userskills.ErrNotFound):
		writeError(w, http.StatusNotFound, "skill_not_found", err.Error())
	case errors.Is(err, userskills.ErrNameConflict):
		writeError(w, http.StatusConflict, "skill_name_conflict", err.Error())
	case errors.Is(err, userskills.ErrInvalidName):
		writeError(w, http.StatusUnprocessableEntity, "invalid_skill_name", err.Error())
	case errors.Is(err, userskills.ErrDescription), errors.Is(err, userskills.ErrInstructions):
		writeError(w, http.StatusUnprocessableEntity, "invalid_skill", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "skill_failed", err.Error())
	}
}
