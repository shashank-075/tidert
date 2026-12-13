package mcp

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/pkg/module"
)

func (m *Module) applyServerAuth(spec connectSpec, sc schema.MCPServerConfig, ac module.AuthContext) connectSpec {
	if normTransport(spec.Transport) != "stdio" || ac.Token == "" {
		return spec
	}
	envVar := ac.EnvTokenVar
	if envVar == "" && sc.Auth != nil {
		envVar = sc.Auth.EnvTokenVar
	}
	if envVar != "" {
		spec.Env = mergeEnv(spec.Env, map[string]string{envVar: ac.Token})
		spec.AuthFP = authFingerprint(ac)
	}
	return spec
}

func authFingerprint(ac module.AuthContext) string {
	h := sha256.Sum256([]byte(ac.Token + "\x00" + ac.RefreshToken + "\x00" + ac.ClientID))
	return hex.EncodeToString(h[:8])
}

func mergeEnv(base, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}
