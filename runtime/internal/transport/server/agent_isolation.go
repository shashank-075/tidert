package server

import "github.com/tidert/tidert/runtime/internal/platform/config"

// isolatesAgents says whether agent commands must run in the sandbox and stay
// off internal addresses. Any server where users sign in is shared, so it is
// isolated like the cloud; only a daemon without authentication, which
// config.Validate keeps on this machine for its one user, runs them directly.
// Resource limits (cgroups) stay tied to the cloud, which delegates cgroups.
func isolatesAgents(cfg *config.Config) bool {
	return cfg != nil && (cfg.Server.Cloud || cfg.Auth.Enabled)
}

func (d *Daemon) isolatesAgents() bool {
	return d != nil && isolatesAgents(d.cfg)
}
