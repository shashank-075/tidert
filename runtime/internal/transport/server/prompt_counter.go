package server

import (
	"context"
	"errors"

	"github.com/tidert/tidert/runtime/internal/application/contextsvc"
)

type promptCounter struct{ d *Daemon }

func (p promptCounter) CountTexts(ctx context.Context, sessionID, provider, model string, texts []string) ([]int, error) {
	bg := p.d.contextBG.Load()
	if bg == nil {
		return nil, errors.New("server: the token counter is not running")
	}
	return bg.CountTexts(ctx, texts, provider, model, p.auth(ctx, sessionID, provider))
}

func (p promptCounter) auth(ctx context.Context, sessionID, provider string) contextsvc.Auth {
	var a contextsvc.Auth
	st, err := p.d.sessionStore.State(sessionID)
	if err != nil || st == nil {
		return a
	}
	snap := st.Snapshot()
	if p.d.credResolver != nil && snap.UserID != "" {
		if _, _, byok := (&contextViewSource{d: p.d}).brain(snap.AppID, snap.EntryAgent); byok {
			if key, base, ok := p.d.credResolver.Lookup(ctx, snap.UserID, provider); ok {
				a.APIKey, a.BaseURL = key, base
				return a
			}
		}
	}
	if p.d.sessionRunner != nil {
		a.UserJWT = p.d.sessionRunner.LastJWT(sessionID)
	}
	return a
}
