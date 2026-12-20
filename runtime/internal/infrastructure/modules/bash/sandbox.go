package bash

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/workdir"
	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/internal/infrastructure/cgjail"
)

const (
	SandboxEnv          = "TIDE_SANDBOX"
	SandboxNetAppsEnv   = "TIDE_SANDBOX_NETWORK_APPS"
	SandboxLimitsEnv    = "TIDE_SANDBOX_LIMITS"
	SandboxProbeAddrEnv = "TIDE_SANDBOX_PROBE_ADDR"
	sandboxHome         = "/tmp/home"
	sandboxID           = "1000"
	sandboxPath         = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	defaultJailLimits   = "--fsize=2147483648 --nofile=4096 --core=0"
	sandboxProbeWindow  = 10 * time.Second
)

var errSandboxUnavailable = errors.New("commands are disabled: the isolated sandbox could not start on this server")

var errLimitsUnavailable = errors.New("commands are disabled: resource limits could not be set up on this server")

var errNetworkFilterMissing = errors.New("commands are disabled: agents with network access could reach the server's internal services")

const sandboxRecheck = 5 * time.Minute

type jail struct {
	dir     string
	ro      []string
	network bool
	company string
}

var errSandboxInvalidMode = errors.New("commands are disabled: unrecognized TIDE_SANDBOX mode")

func sandboxMode() string {
	return strings.ToLower(strings.TrimSpace(os.Getenv(SandboxEnv)))
}

func sandboxDisabledMode(m string) bool {
	switch m {
	case "", "none", "off", "0", "false", "no":
		return true
	}
	return false
}

func sandboxBwrapMode(m string) bool {
	switch m {
	case "bwrap", "1", "true", "on", "yes":
		return true
	}
	return false
}

func sandboxRequired() bool {
	return !sandboxDisabledMode(sandboxMode())
}

func networkApps() map[string]bool {
	out := map[string]bool{}
	for _, a := range strings.Split(os.Getenv(SandboxNetAppsEnv), ",") {
		if a = strings.TrimSpace(a); a != "" {
			out[a] = true
		}
	}
	return out
}

// networkFor: every agent's commands reach the internet (the agents firewall
// keeps them off the server and private networks), unless the operator named
// the only apps that may.
func networkFor(appID string) bool {
	only := networkApps()
	return len(only) == 0 || only["*"] || only[appID]
}

func jailFor(ctx context.Context, dir string, extraRO ...string) *jail {
	if !sandboxRequired() {
		return nil
	}
	j := &jail{dir: dir}
	for _, p := range extraRO {
		if p = strings.TrimSpace(p); p != "" {
			j.ro = append(j.ro, p)
		}
	}
	if id, ok := tool.IdentityFromContext(ctx); ok {
		j.network = networkFor(id.AppID)
		if assets := workdir.CompanyAssetsDir("", id.UserID); assets != "" {
			j.ro = append(j.ro, assets)
			j.company = assets
		}
	}
	return j
}

var systemReadOnly = []string{"/usr", "/etc/alternatives", "/etc/ssl", "/etc/ca-certificates", "/etc/pki", "/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf", "/etc/localtime", "/etc/mime.types", "/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d", "/etc/fonts", "/etc/python3", "/etc/gitconfig", "/etc/libreoffice"}

var mergedUsrLinks = [][2]string{{"usr/bin", "/bin"}, {"usr/sbin", "/sbin"}, {"usr/lib", "/lib"}, {"usr/lib64", "/lib64"}, {"usr/lib32", "/lib32"}}

func bwrapArgs(j *jail) []string {
	args := []string{"--unshare-all", "--unshare-user", "--disable-userns", "--uid", sandboxID, "--gid", sandboxID, "--die-with-parent", "--new-session", "--clearenv"}
	if j.network {
		args = append(args, "--share-net")
	}
	for _, p := range systemReadOnly {
		args = append(args, "--ro-bind-try", p, p)
	}
	for _, l := range mergedUsrLinks {
		if _, err := os.Lstat(l[1]); err == nil {
			if target, lerr := os.Readlink(l[1]); lerr == nil && strings.TrimPrefix(target, "/") == l[0] {
				args = append(args, "--symlink", l[0], l[1])
			} else {
				args = append(args, "--ro-bind-try", l[1], l[1])
			}
		}
	}
	args = append(args, "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--dir", sandboxHome)
	if passwd, group, ok := identityFiles(); ok {
		args = append(args, "--ro-bind", passwd, "/etc/passwd", "--ro-bind", group, "/etc/group")
	}
	for _, p := range j.ro {
		args = append(args, "--ro-bind-try", p, p)
	}
	if j.dir != "" {
		tideMeta := filepath.Join(j.dir, ".tide")
		_ = os.MkdirAll(tideMeta, 0o755)
		args = append(args, "--bind", j.dir, j.dir)
		if fi, err := os.Lstat(tideMeta); err == nil && fi.IsDir() {
			args = append(args, "--ro-bind", tideMeta, tideMeta)
		}
		appDBDir := filepath.Join(j.dir, ".appdb")
		if fi, err := os.Lstat(appDBDir); err == nil && fi.IsDir() {
			args = append(args, "--ro-bind", appDBDir, appDBDir)
		}
		args = append(args, "--chdir", j.dir)
	}
	return append(args, "--remount-ro", "/")
}

func jailEnv(env []string, j *jail) []string {
	out := make([]string, 0, len(env)+3)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "HOME", "TMPDIR", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "USER", "LOGNAME", "PATH":
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "HOME="+sandboxHome, "TMPDIR=/tmp", "XDG_CACHE_HOME="+sandboxHome+"/.cache", "USER=agent", "LOGNAME=agent", "PATH="+jailPath(env, j))
	if j.company != "" {
		out = append(out, "TIDE_COMPANY_FILES="+j.company)
	}
	return out
}

func jailPath(env []string, j *jail) string {
	visible := append([]string{"/usr", j.dir}, j.ro...)
	var keep []string
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if k != "PATH" {
			continue
		}
		for _, d := range filepath.SplitList(v) {
			for _, root := range visible {
				if root != "" && (d == root || strings.HasPrefix(d, root+"/")) && !strings.Contains(sandboxPath+":", d+":") {
					keep = append(keep, d)
					break
				}
			}
		}
	}
	return strings.Join(append(keep, sandboxPath), ":")
}

func limitsArgs() []string {
	spec := os.Getenv(SandboxLimitsEnv)
	if strings.TrimSpace(spec) == "" {
		spec = defaultJailLimits
	}
	return strings.Fields(spec)
}

func (j *jail) command(path string, args []string, env []string) (string, []string) {
	if j == nil {
		return path, args
	}
	full := bwrapArgs(j)
	for _, kv := range jailEnv(env, j) {
		k, v, _ := strings.Cut(kv, "=")
		full = append(full, "--setenv", k, v)
	}
	full = append(full, "--")
	if prlimit, err := exec.LookPath("prlimit"); err == nil {
		full = append(full, prlimit)
		full = append(full, limitsArgs()...)
		full = append(full, "--")
	}
	full = append(full, path)
	full = append(full, args...)
	filter, err := seccompFile()
	if err != nil {
		return bwrapPath(), full
	}
	return "/bin/sh", append([]string{"-c", `exec /usr/bin/env -i "$@" 9<"$0"`, filter, bwrapPath(), "--seccomp", "9"}, full...)
}

func bwrapPath() string {
	if p, err := exec.LookPath("bwrap"); err == nil {
		return p
	}
	return "bwrap"
}

var (
	probeMu     sync.Mutex
	probeAt     time.Time
	probeResult error
)

func sandboxReady() error {
	mode := sandboxMode()
	if sandboxDisabledMode(mode) {
		return nil
	}
	if !sandboxBwrapMode(mode) {
		return fmt.Errorf("%w: %q", errSandboxInvalidMode, mode)
	}
	probeMu.Lock()
	defer probeMu.Unlock()
	if !probeAt.IsZero() && ((probeResult == nil && time.Since(probeAt) < sandboxRecheck) || (probeResult != nil && time.Since(probeAt) < sandboxProbeWindow)) {
		return probeResult
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		probeAt, probeResult = time.Now(), errors.Join(errSandboxUnavailable, err)
		return probeResult
	}
	if _, err := seccompFile(); err != nil {
		probeAt, probeResult = time.Now(), errors.Join(errSandboxUnavailable, err)
		return probeResult
	}
	if os.Getenv(cgjail.RequiredEnv) == "1" && cgjail.JailsDir() == "" {
		probeAt, probeResult = time.Now(), errLimitsUnavailable
		return probeResult
	}
	dir, err := os.MkdirTemp("", "sandbox-probe-")
	if err != nil {
		probeAt, probeResult = time.Now(), errSandboxUnavailable
		return probeResult
	}
	defer os.RemoveAll(dir)
	j := &jail{dir: dir}
	path, args := j.command("/bin/sh", []string{"-c", "true"}, nil)
	cmd := exec.Command(path, args...)
	cg, cgErr := j.limits()
	if cgErr != nil {
		probeAt, probeResult = time.Now(), errors.Join(errLimitsUnavailable, cgErr)
		return probeResult
	}
	defer cg.Close()
	cg.Attach(cmd)
	if out, rerr := cmd.CombinedOutput(); rerr != nil {
		probeResult = errors.Join(errSandboxUnavailable, errors.New(strings.TrimSpace(string(out))))
	} else {
		probeResult = networkFilterProbe(dir)
	}
	probeAt = time.Now()
	return probeResult
}

func skillsDirOf(appDir string) string {
	if appDir == "" {
		return ""
	}
	return filepath.Join(appDir, "skills")
}

func (j *jail) limits() (*cgjail.Jail, error) {
	if j == nil {
		return nil, nil
	}
	return cgjail.New(cgjail.JailsDir(), cgjail.CommandLimits())
}

func oomNote(cg *cgjail.Jail) string {
	if !cg.OOMKilled() {
		return ""
	}
	return fmt.Sprintf("\n[stopped: the command used more than its %d MB of memory]", cgjail.CommandLimits().MemoryBytes>>20)
}

func SandboxHealth() error { return sandboxReady() }

func ValidateSandboxEnv() error {
	mode := sandboxMode()
	if sandboxDisabledMode(mode) || sandboxBwrapMode(mode) {
		return nil
	}
	return fmt.Errorf("%w: %q", errSandboxInvalidMode, mode)
}

var (
	identityOnce   sync.Once
	identityPasswd string
	identityGroup  string
)

func identityFiles() (string, string, bool) {
	identityOnce.Do(func() {
		dir, err := os.MkdirTemp("", "tide-sandbox-identity-")
		if err != nil {
			return
		}
		passwd := fmt.Sprintf("root:x:0:0::/root:/usr/sbin/nologin\nagent:x:%s:%s::%s:/bin/bash\nnobody:x:65534:65534::/nonexistent:/usr/sbin/nologin\n", sandboxID, sandboxID, sandboxHome)
		group := fmt.Sprintf("root:x:0:\nagent:x:%s:\nnogroup:x:65534:\n", sandboxID)
		p, g := filepath.Join(dir, "passwd"), filepath.Join(dir, "group")
		if os.WriteFile(p, []byte(passwd), 0o644) != nil || os.WriteFile(g, []byte(group), 0o644) != nil {
			return
		}
		identityPasswd, identityGroup = p, g
	})
	return identityPasswd, identityGroup, identityPasswd != ""
}

var (
	seccompOnce sync.Once
	seccompPath string
	seccompErr  error
)

func seccompFile() (string, error) {
	seccompOnce.Do(func() {
		prog, err := seccompProgram()
		if err != nil {
			seccompErr = err
			return
		}
		dir, err := os.MkdirTemp("", "tide-sandbox-seccomp-")
		if err != nil {
			seccompErr = err
			return
		}
		p := filepath.Join(dir, "filter.bpf")
		if err := os.WriteFile(p, prog, 0o400); err != nil {
			seccompErr = err
			return
		}
		seccompPath = p
	})
	return seccompPath, seccompErr
}

func networkFilterProbe(dir string) error {
	return internalReachable(dir)
}

// internalReachable fails when code in a networked sandbox could open a
// connection to the server's own internal services (the probe address).
func internalReachable(dir string) error {
	addr := strings.TrimSpace(os.Getenv(SandboxProbeAddrEnv))
	if addr == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil
	}
	j := &jail{dir: dir, network: true}
	path, args := j.command("/bin/bash", []string{"--norc", "-c", fmt.Sprintf("exec 3<>/dev/tcp/%s/%s", host, port)}, nil)
	cmd := exec.Command(path, args...)
	cg, cgErr := j.limits()
	if cgErr != nil {
		return errors.Join(errLimitsUnavailable, cgErr)
	}
	defer cg.Close()
	cg.Attach(cmd)
	if cmd.Run() == nil {
		return errNetworkFilterMissing
	}
	return nil
}
