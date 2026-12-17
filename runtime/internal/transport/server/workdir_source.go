package server

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/application/workdir"
	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
)

// appPathPrefix lets an `allowed_paths` entry point at ANOTHER installed
// app's own bundle directory - `app:tide-docs/docs` rather than a
// literal absolute path, which would only be correct on the machine it was
// typed on (desktop/server/self-hosted all install apps under different
// roots). Mirrors bundleWorkdirPrefix's exact same idea (api_sessions.go)
// for runtime.workdir, applied to this second, independent consumer of an
// app id → BundleDir lookup.
const appPathPrefix = "app:"

type sessionPathPolicies struct {
	store *sessionstore.Bus
	apps  appmgr.Manager
}

func (s sessionPathPolicies) PathPolicyFor(appID, sessionID string) (workdir.PathPolicy, bool) {
	if s.store == nil {
		return workdir.PathPolicy{}, false
	}
	lookupID := sessionID
	if root, _, isSub := sessionstore.SubAgentSession(sessionID); isSub {
		lookupID = root
	}
	st, err := s.store.State(lookupID)
	if err != nil || st == nil {
		return workdir.PathPolicy{}, false
	}
	st.RLock()
	root := st.Workdir
	st.RUnlock()
	if root == "" {
		return workdir.PathPolicy{}, false
	}
	extra, aliases, readOnly, unrestricted := s.appConstraints(appID)
	return workdir.NewPolicy(workdir.Options{
		Root:         root,
		AllowedExtra: extra,
		Aliases:      aliases,
		ReadOnly:     readOnly,
		Unrestricted: unrestricted,
	}), true
}

func (s sessionPathPolicies) appConstraints(appID string) (allowed []string, aliases map[string]string, readOnly []string, unrestricted bool) {
	if s.apps == nil {
		return nil, nil, nil, false
	}
	ctx := context.Background()
	rt, err := s.apps.Get(ctx, appID)
	if err != nil || rt == nil || rt.Definition == nil || rt.Definition.Tools == nil {
		return nil, nil, nil, false
	}
	callerOwner := ""
	if rt.Meta != nil {
		callerOwner = rt.Meta.OwnerUserID
	}
	addEntry := func(str string) {
		if str == "" {
			return
		}
		if !strings.HasPrefix(str, appPathPrefix) && safehttp.EgressGuarded() && callerOwner != "" {
			return
		}
		resolved, ok := s.resolveAllowedPath(ctx, callerOwner, str)
		if !ok {
			return
		}
		allowed = append(allowed, resolved)
		if strings.HasPrefix(str, appPathPrefix) {
			if aliases == nil {
				aliases = make(map[string]string)
			}
			aliases[str] = resolved
		}
	}
	for _, mb := range rt.Definition.Tools.Modules {
		if mb.Constraints == nil {
			continue
		}
		if v, ok := mb.Constraints["unrestricted"].(bool); ok && v {
			if !safehttp.EgressGuarded() || callerOwner == "" {
				unrestricted = true
			}
		}
		switch ap := mb.Constraints["allowed_paths"].(type) {
		case []any:
			for _, p := range ap {
				if str, ok := p.(string); ok {
					addEntry(str)
				}
			}
		case []string:
			for _, str := range ap {
				addEntry(str)
			}
		}
	}
	if fs, ok := rt.Definition.Tools.Modules[filesystemModuleID]; ok {
		for _, resolved := range s.resolveMounts(ctx, callerOwner, rt.BundleDir, fs.Config) {
			allowed = append(allowed, resolved.path)
			if aliases == nil {
				aliases = make(map[string]string)
			}
			aliases["mount:"+resolved.name] = resolved.path
			if resolved.readOnly {
				readOnly = append(readOnly, resolved.path)
			}
		}
	}
	return allowed, aliases, readOnly, unrestricted
}

// filesystemModuleID is the module key `mounts:` config lives under -
// tools.modules.filesystem.config.mounts, per the Mount schema declared on
// filesystem.Config (internal/infrastructure/modules/filesystem/module.go).
const filesystemModuleID = "filesystem"

type resolvedMount struct {
	name     string
	path     string
	readOnly bool
}

// reservedBundleNames mirrors the compiler's own CheckFilesystemMounts guard
// (internal/application/compiler/validate/filesystem_mounts.go) - a mount can never BE
// one of TideRT's own bundle-internal paths. Checked again here, at
// resolution time, as defense in depth for a bundle that predates that
// compiler check (an old app.frc compiled before this validation existed).
var reservedBundleNames = map[string]bool{
	".tide":    true,
	"app.yaml": true,
	"app.frc":  true,
	"":         true,
	".":        true,
}

// resolveMounts reads tools.modules.filesystem.config.mounts (a []any of
// {name, path, mode} maps - Config is the generic map[string]any every
// module's config decodes into at this layer, same as allowed_paths above)
// and resolves each entry's Path to a real, install-specific absolute
// directory: `app:<id>/<rel>` reuses resolveAllowedPath (another app's
// bundle), anything else is resolved relative to THIS app's own BundleDir -
// the same bundle-relative idea as bundleWorkdirPrefix (api_sessions.go),
// applied to a second, independent root instead of the sole session workdir.
func (s sessionPathPolicies) resolveMounts(ctx context.Context, callerOwner, bundleDir string, config map[string]any) []resolvedMount {
	raw, ok := config["mounts"]
	if !ok {
		return nil
	}
	entries, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []resolvedMount
	for _, e := range entries {
		m, ok := e.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		path, _ := m["path"].(string)
		// mode isn't consulted: read_write isn't implemented yet (the
		// compiler's schema enum only accepts "read_only" - see Mount.Mode,
		// internal/infrastructure/modules/filesystem/module.go), so every mount is
		// read-only here regardless, as defense in depth against a bundle
		// compiled before that enum existed.
		name = strings.TrimSpace(name)
		path = strings.TrimSpace(path)
		if name == "" || path == "" {
			continue
		}
		var resolved string
		if strings.HasPrefix(path, appPathPrefix) {
			r, ok := s.resolveAllowedPath(ctx, callerOwner, path)
			if !ok {
				continue
			}
			resolved = r
		} else {
			clean := filepath.Clean(filepath.FromSlash(path))
			slashClean := filepath.ToSlash(clean)
			if reservedBundleNames[slashClean] || strings.HasPrefix(slashClean, ".tide/") || strings.HasPrefix(slashClean, ".appdb/") || strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
				continue
			}
			if bundleDir == "" {
				continue
			}
			target, ok := withinDir(bundleDir, filepath.Join(bundleDir, clean))
			if !ok {
				continue
			}
			resolved = target
		}
		out = append(out, resolvedMount{
			name:     name,
			path:     resolved,
			readOnly: true,
		})
	}
	return out
}

// resolveAllowedPath expands an `app:<app_id>/<rel>` entry to that OTHER
// app's real on-disk bundle path (rel may be empty for the bundle root).
// Any other value is a literal path, unchanged - the pre-existing behavior
// for every app.yaml that predates this prefix. A target app that isn't
// installed drops the entry rather than granting a path that resolves to
// nothing useful.
func (s sessionPathPolicies) resolveAllowedPath(ctx context.Context, callerOwner, raw string) (string, bool) {
	rest, ok := strings.CutPrefix(raw, appPathPrefix)
	if !ok {
		return raw, true
	}
	targetApp, rel, _ := strings.Cut(rest, "/")
	if targetApp == "" || rel == "" || s.apps == nil {
		return "", false
	}
	cleanRel := filepath.ToSlash(filepath.Clean(filepath.FromSlash(rel)))
	if filepath.IsAbs(rel) || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") ||
		reservedBundleNames[cleanRel] || strings.HasPrefix(cleanRel, ".tide/") || strings.HasPrefix(cleanRel, ".appdb/") {
		return "", false
	}
	rt, err := s.apps.Get(ctx, targetApp)
	if err != nil || rt == nil || rt.BundleDir == "" {
		return "", false
	}
	if rt.Meta != nil && rt.Meta.OwnerUserID != "" && rt.Meta.OwnerUserID != callerOwner {
		return "", false
	}
	target, ok := withinDir(rt.BundleDir, filepath.Join(rt.BundleDir, filepath.FromSlash(cleanRel)))
	if !ok {
		return "", false
	}
	return target, true
}
