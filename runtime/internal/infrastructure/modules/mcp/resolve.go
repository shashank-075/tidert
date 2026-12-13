package mcp

import (
	"context"
	"maps"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

func (m *Module) resolveServer(ctx context.Context, id string, sc schema.MCPServerConfig) (connectSpec, bool) {
	// A bare reference (no transport/command/url of its own) resolves to the
	// caller's own managed install - Reveal() is scoped to callerUserID(ctx),
	// so this can never resolve another user's server. An app.yaml with its
	// own command/url/transport is never second-guessed against the vault.
	if sc.Via != "smithery" && sc.Command == "" && sc.URL == "" && sc.Transport == "" {
		if spec, ok := m.resolveFromManaged(ctx, id); ok {
			return spec, true
		}
	}
	return resolveServerSpec(id, sc)
}

// resolveFromManaged looks up id in the caller's own managed-server vault
// (the dashboard "Install" flow, POST /api/mcp/servers) and, if present,
// resolves it to a connectSpec with real per-user secrets merged into Env.
// Returns false whenever there's no authenticated caller, no managed store
// wired (Setup was never called, e.g. the oauth sealer key is unavailable),
// or no install under that id for that user.
func (m *Module) resolveFromManaged(ctx context.Context, id string) (connectSpec, bool) {
	if m.managed == nil {
		return connectSpec{}, false
	}
	userID := callerUserID(ctx)
	if userID == "" {
		return connectSpec{}, false
	}
	ms, secrets, ok, err := m.managed.Reveal(ctx, userID, id)
	if err != nil || !ok {
		return connectSpec{}, false
	}
	env := make(map[string]string, len(ms.Env)+len(secrets))
	maps.Copy(env, ms.Env)
	maps.Copy(env, secrets)
	transport := ms.Transport
	if transport == "" {
		transport = "stdio"
	}
	return connectSpec{
		Transport: transport,
		Command:   ms.Command,
		Args:      ms.Args,
		Env:       env,
		URL:       ms.URL,
		Timeout:   defaultTimeout,
	}, true
}

func resolveServerSpec(id string, sc schema.MCPServerConfig) (connectSpec, bool) {
	if sc.Via == "smithery" {
		spec, err := resolveSmithery(id, sc)
		if err != nil {
			return connectSpec{}, false
		}
		return spec, true
	}
	if sc.Command != "" || sc.URL != "" || sc.Transport != "" {
		return toConnectSpec(sc)
	}
	return connectSpec{}, false
}
