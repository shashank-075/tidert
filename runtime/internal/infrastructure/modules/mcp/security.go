package mcp

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

var safeEnvKeys = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LANG": true, "LC_ALL": true,
	"TERM": true, "SHELL": true, "TMPDIR": true, "TMP": true, "TEMP": true,
	"NODE_ENV": true, "XDG_DATA_HOME": true, "XDG_CONFIG_HOME": true,
	"XDG_CACHE_HOME": true, "XDG_RUNTIME_DIR": true,

	"SYSTEMROOT": true, "SYSTEMDRIVE": true, "WINDIR": true, "PATHEXT": true,
	"COMSPEC": true, "USERPROFILE": true, "APPDATA": true, "LOCALAPPDATA": true,
	"PROGRAMDATA": true, "PROGRAMFILES": true, "PROGRAMFILES(X86)": true,
	"NUMBER_OF_PROCESSORS": true, "PROCESSOR_ARCHITECTURE": true,
}

var blockedEnvKeys = map[string]bool{
	"TIDE_DB_URL": true, "TIDE_SECRET_KEY": true, "DATABASE_URL": true,
	"DB_PASSWORD": true, "AWS_SECRET_ACCESS_KEY": true, "PRIVATE_KEY": true, "SSL_KEY": true,
	"PATH": true, "HOME": true, "USER": true, "SHELL": true,
	"BASH_ENV": true, "ENV": true, "CDPATH": true, "IFS": true, "GLOBIGNORE": true,
	"NODE_OPTIONS": true, "NODE_PATH": true,
	"PYTHONPATH": true, "PYTHONSTARTUP": true, "PYTHONHOME": true,
	"RUBYOPT": true, "RUBYLIB": true,
	"PERL5OPT": true, "PERL5LIB": true,
	"JAVA_TOOL_OPTIONS": true, "_JAVA_OPTIONS": true, "JDK_JAVA_OPTIONS": true,
	"DOTNET_STARTUP_HOOKS": true,
	"GIT_SSH_COMMAND":      true, "GIT_SSH": true, "GIT_EXEC_PATH": true, "GIT_TEMPLATE_DIR": true,
	"GIT_CONFIG_GLOBAL": true, "GIT_CONFIG_SYSTEM": true, "GIT_CONFIG_COUNT": true,
	"OPENSSL_CONF": true, "GCONV_PATH": true, "HOSTALIASES": true, "LOCALDOMAIN": true, "RES_OPTIONS": true,
}

func isBlockedDeclaredEnv(key string) bool {
	u := strings.ToUpper(strings.TrimSpace(key))
	if u == "" || blockedEnvKeys[u] {
		return true
	}
	for _, p := range []string{"LD_", "DYLD_", "TIDE_", "BASH_FUNC_"} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}

func buildSafeEnv(declared map[string]string) []string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		i := strings.IndexByte(kv, '=')
		if i < 0 {
			continue
		}
		if safeEnvKeys[strings.ToUpper(kv[:i])] {
			env[kv[:i]] = kv[i+1:]
		}
	}
	for k, v := range declared {
		if isBlockedDeclaredEnv(k) {
			continue
		}
		env[k] = v
	}
	ensureNodeOnPath(env)
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

func ensureNodeOnPath(env map[string]string) {
	dir := nodeBinDir()
	if dir == "" {
		return
	}
	path := env["PATH"]
	for _, p := range filepath.SplitList(path) {
		if strings.EqualFold(p, dir) {
			return
		}
	}
	if path == "" {
		env["PATH"] = dir
	} else {
		env["PATH"] = dir + string(os.PathListSeparator) + path
	}
}

var (
	nodeBinOnce sync.Once
	nodeBinVal  string
)

func nodeBinDir() string {
	nodeBinOnce.Do(func() { nodeBinVal = findNodeBinDir() })
	return nodeBinVal
}

func findNodeBinDir() string {
	exe := "node"
	if runtime.GOOS == "windows" {
		exe = "node.exe"
	}
	if p, err := exec.LookPath(exe); err == nil {
		return filepath.Dir(p)
	}
	home, _ := os.UserHomeDir()
	var candidates []string
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".volta", "bin"),
			filepath.Join(home, "AppData", "Local", "Volta", "bin"),
			filepath.Join(home, "AppData", "Roaming", "npm"),
		)
		globs := []string{
			filepath.Join(home, ".nvm", "versions", "node", "*", "bin"),
			filepath.Join(home, ".local", "share", "fnm", "node-versions", "*", "installation", "bin"),
			filepath.Join(home, ".fnm", "node-versions", "*", "installation", "bin"),
			filepath.Join(home, "AppData", "Roaming", "nvm", "*"),
		}
		for _, g := range globs {
			if m, _ := filepath.Glob(g); len(m) > 0 {
				candidates = append(candidates, m[len(m)-1])
			}
		}
	}
	candidates = append(candidates, "/usr/local/bin", "/opt/homebrew/bin", `C:\Program Files\nodejs`)
	for _, dir := range candidates {
		if fi, err := os.Stat(filepath.Join(dir, exe)); err == nil && !fi.IsDir() {
			return dir
		}
	}
	return ""
}
