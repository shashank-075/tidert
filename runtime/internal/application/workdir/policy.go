package workdir

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type PathPolicy struct {
	root         string
	allowedExtra []string
	readOnly     []string
	unrestricted bool
	denied       []string
	tideDir      string
	aliases      map[string]string
}

type Options struct {
	Root         string
	AllowedExtra []string
	Unrestricted bool
	Home         string
	// Aliases lets a caller-facing path use a symbolic prefix (e.g.
	// "app:tide-docs/docs") instead of the real, install-specific
	// absolute directory it resolves to. Without this, AllowedExtra widens
	// what's REACHABLE but gives the agent no way to actually ADDRESS it -
	// it would have to already know an absolute path that differs on every
	// install. Keys should match AllowedExtra entries 1:1 (same symbolic
	// string used to declare the allowed root); Enforce substitutes the
	// alias prefix for its resolved target before the normal checks run.
	Aliases map[string]string
	// ReadOnly names a subset of AllowedExtra roots (by resolved path, same
	// values, or the pre-resolution string - both are normalized the same
	// way as AllowedExtra) that Enforce still permits reaching (read/glob/
	// grep) but DeniesWrite rejects for write/edit/multi_edit/delete. The
	// primary Root and any AllowedExtra entry not listed here stay fully
	// read-write, exactly like before this field existed - additive only.
	ReadOnly []string
}

func NewPolicy(opts Options) PathPolicy {
	p := PathPolicy{unrestricted: opts.Unrestricted}
	if opts.Root != "" {
		p.root = canonicalRecent(opts.Root)
	}
	for _, e := range opts.AllowedExtra {
		if e = strings.TrimSpace(e); e != "" {
			p.allowedExtra = append(p.allowedExtra, canonicalRecent(expandHome(e, opts.Home)))
		}
	}
	for _, e := range opts.ReadOnly {
		if e = strings.TrimSpace(e); e != "" {
			p.readOnly = append(p.readOnly, canonicalRecent(expandHome(e, opts.Home)))
		}
	}
	if len(opts.Aliases) > 0 {
		p.aliases = make(map[string]string, len(opts.Aliases))
		for k, v := range opts.Aliases {
			k = strings.TrimSpace(k)
			if k == "" || v == "" {
				continue
			}
			p.aliases[k] = canonicalRecent(expandHome(v, opts.Home))
		}
	}
	p.denied = daemonSecretPaths(opts.Home)
	p.tideDir = resolveTideDir(opts.Home)
	return p
}

// resolveAlias substitutes a known symbolic prefix (e.g.
// "app:tide-docs/docs") for its real resolved directory, so a caller can
// address an AllowedExtra root by the same symbolic name it was granted
// under instead of needing to already know an install-specific absolute
// path. Exact match or a path underneath it; anything else is returned
// unchanged for the normal abs/relative handling in Enforce.
func (p PathPolicy) resolveAlias(raw string) string {
	for prefix, target := range p.aliases {
		if raw == prefix {
			return target
		}
		if rest, ok := strings.CutPrefix(raw, prefix+"/"); ok {
			return filepath.Join(target, rest)
		}
	}
	return raw
}

func (p PathPolicy) Root() string { return p.root }

func (p PathPolicy) HasWorkdir() bool { return p.root != "" }

// Rel returns a workdir-relative slash path for agent-facing results.
// If abs is outside the workdir or no root is set, abs is returned cleaned.
func (p PathPolicy) Rel(abs string) string {
	abs = filepath.Clean(abs)
	if p.root == "" {
		return filepath.ToSlash(abs)
	}
	rel, err := filepath.Rel(p.root, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(abs)
	}
	return filepath.ToSlash(rel)
}

func (p PathPolicy) Enforce(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("path must not be empty")
	}
	if len(p.aliases) > 0 {
		raw = p.resolveAlias(raw)
	}

	var abs string
	if filepath.IsAbs(raw) {
		abs = filepath.Clean(raw)
	} else {
		if p.root == "" {
			return "", fmt.Errorf("no workdir: cannot resolve relative path %q", raw)
		}
		abs = filepath.Clean(filepath.Join(p.root, raw))
	}

	resolved := resolveExistingPrefix(abs)

	if p.isDenied(resolved) {
		return "", fmt.Errorf("path %q is a protected daemon secret", raw)
	}
	if p.root != "" && within(p.root, resolved) {
		return resolved, nil
	}
	for _, extra := range p.allowedExtra {
		if within(extra, resolved) {
			return resolved, nil
		}
	}
	if p.tideDir != "" && (resolved == p.tideDir || within(p.tideDir, resolved)) {
		return "", fmt.Errorf("path %q is inside protected daemon state", raw)
	}
	if p.unrestricted {
		return resolved, nil
	}
	return "", fmt.Errorf("path %q escapes the workdir", raw)
}

func (p PathPolicy) IsAllowed(raw string) bool {
	_, err := p.Enforce(raw)
	return err == nil
}

// DeniesWrite reports whether an already-resolved, already-Enforce'd absolute
// path falls under a root declared read-only (Options.ReadOnly). Callers that
// write to disk (write/edit/multi_edit/delete) must check this AFTER
// Enforce/resolveCtx succeeds and BEFORE touching the filesystem; Enforce
// itself is intentionally left unchanged so every existing read-path caller
// keeps working exactly as before.
func (p PathPolicy) DeniesWrite(resolved string) bool {
	for _, ro := range p.readOnly {
		if within(ro, resolved) {
			return true
		}
	}
	return false
}

// ResolveMount looks up an alias registered under the "mount:<name>" key
// (see the filesystem module's Config.Mounts) and returns its resolved
// absolute directory, so glob/grep can scope a walk to exactly that mount
// without falling back to the generic single-root base they use by default.
func (p PathPolicy) ResolveMount(name string) (string, bool) {
	target, ok := p.aliases["mount:"+name]
	return target, ok
}

// MountNames returns the declared mount names (the "<name>" of each
// "mount:<name>" alias), sorted for stable output. Empty when the app declares
// no mounts - callers use this to auto-extend a workdir search across every
// mounted folder generically, without hardcoding any mount name.
func (p PathPolicy) MountNames() []string {
	var names []string
	for k := range p.aliases {
		if n, ok := strings.CutPrefix(k, "mount:"); ok && n != "" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

func (p PathPolicy) isDenied(resolved string) bool {
	for _, d := range p.denied {
		if resolved == d || within(d, resolved) {
			return true
		}
	}
	return false
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

var evalSymlinks = filepath.EvalSymlinks

const recentCanonicalMax = 4096

var recentCanonical = struct {
	mu sync.Mutex
	m  map[string]resolvedBase
}{m: map[string]resolvedBase{}}

func resetRecentCanonical() {
	recentCanonical.mu.Lock()
	recentCanonical.m = map[string]resolvedBase{}
	recentCanonical.mu.Unlock()
}

func canonicalRecent(p string) string {
	now := time.Now()
	recentCanonical.mu.Lock()
	rb, ok := recentCanonical.m[p]
	recentCanonical.mu.Unlock()
	if ok && now.Before(rb.until) {
		return rb.path
	}
	real := canonical(p)
	recentCanonical.mu.Lock()
	if len(recentCanonical.m) >= recentCanonicalMax {
		recentCanonical.m = map[string]resolvedBase{}
	}
	recentCanonical.m[p] = resolvedBase{path: real, until: now.Add(canonicalBaseFor)}
	recentCanonical.mu.Unlock()
	return real
}

func canonical(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	return resolveExistingPrefix(abs)
}

func resolveExistingPrefix(abs string) string {
	return resolveExistingPrefixDepth(abs, 0)
}

func resolveExistingPrefixDepth(abs string, depth int) string {
	if depth > 40 {
		return abs
	}
	cur := abs
	var tail []string
	for {
		if real, err := evalSymlinks(cur); err == nil {
			if len(tail) == 0 {
				return real
			}
			parts := append([]string{real}, reversed(tail)...)
			return filepath.Join(parts...)
		}
		if target, err := os.Readlink(cur); err == nil {
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(cur), target)
			}
			next := filepath.Clean(target)
			if len(tail) > 0 {
				next = filepath.Join(append([]string{next}, reversed(tail)...)...)
			}
			return resolveExistingPrefixDepth(next, depth+1)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func reversed(s []string) []string {
	out := make([]string, len(s))
	for i, v := range s {
		out[len(s)-1-i] = v
	}
	return out
}

// secretPaths keeps the resolved paths for a second: they are asked for several
// times a turn, and each one is resolved through the file system.
type secretPaths struct {
	paths []string
	at    time.Time
}

var (
	secretPathsMu sync.Mutex
	secretPathsOf = map[string]secretPaths{}
)

func daemonSecretPaths(home string) []string {
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home == "" {
		return nil
	}
	secretPathsMu.Lock()
	defer secretPathsMu.Unlock()
	if c, ok := secretPathsOf[home]; ok && time.Since(c.at) < time.Second {
		return c.paths
	}
	dg := filepath.Join(home, ".tide")
	raw := []string{
		filepath.Join(dg, "auth"),
		filepath.Join(dg, "master.key"),
		filepath.Join(dg, "server.key"),
		filepath.Join(dg, "bg-ops.token"),
		filepath.Join(dg, "config.yaml"),
		filepath.Join(dg, "credentials.json"),
		filepath.Join(dg, "tide.db"),
		filepath.Join(dg, "tide-background.db"),
		filepath.Join(dg, "errors.db"),
		filepath.Join(dg, "kv"),
		filepath.Join(dg, "sessions"),
		filepath.Join(dg, "state"),
		filepath.Join(dg, "logs"),
		filepath.Join(home, ".claude", ".credentials.json"),
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".gnupg"),
		filepath.Join(home, ".kube"),
		filepath.Join(home, ".config", "gcloud"),
		filepath.Join(home, ".docker", "config.json"),
		filepath.Join(home, ".netrc"),
		filepath.Join(home, ".git-credentials"),
	}
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		out = append(out, canonical(r))
	}
	if len(secretPathsOf) > 16 {
		clear(secretPathsOf)
	}
	secretPathsOf[home] = secretPaths{out, time.Now()}
	return out
}

func resolveTideDir(home string) string {
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}
	if home == "" {
		return ""
	}
	return canonicalRecent(filepath.Join(home, ".tide"))
}

func expandHome(p, home string) string {
	if p == "~" || strings.HasPrefix(p, "~"+string(filepath.Separator)) || strings.HasPrefix(p, "~/") {
		if home == "" {
			if h, err := os.UserHomeDir(); err == nil {
				home = h
			}
		}
		if home != "" {
			rest := strings.TrimPrefix(strings.TrimPrefix(p, "~"), string(filepath.Separator))
			rest = strings.TrimPrefix(rest, "/")
			return filepath.Join(home, rest)
		}
	}
	return p
}
