package expr

import (
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/hostenv"
)

func EnvResolver() Resolver {
	return ResolverFunc(func(path []string) (string, error) {
		if len(path) != 1 {
			return "", fmt.Errorf("env: expected single key, got %v", path)
		}
		if v, ok := hostenv.Lookup(path[0]); ok && v != "" {
			return v, nil
		}
		if path[0] == "PWD" && hostenv.Allowed("PWD") {
			if wd, err := os.Getwd(); err == nil {
				return wd, nil
			}
		}
		return "{{env." + path[0] + "}}", nil
	})
}

func StrictEnvResolver() Resolver {
	return ResolverFunc(func(path []string) (string, error) {
		if len(path) != 1 {
			return "", fmt.Errorf("env: expected single key, got %v", path)
		}
		if v, ok := hostenv.Lookup(path[0]); ok {
			return v, nil
		}
		if path[0] == "PWD" && hostenv.Allowed("PWD") {
			if wd, err := os.Getwd(); err == nil {
				return wd, nil
			}
		}
		if !hostenv.Allowed(path[0]) {
			return "", fmt.Errorf("env.%s: this daemon does not let apps read it (add it to apps.env.allow)", path[0])
		}
		return "", fmt.Errorf("env.%s: unresolved (set the variable, give a default with ??, or compile with Strict=false): %w", path[0], ErrUnresolved)
	})
}

func SysResolver() Resolver {
	return ResolverFunc(func(path []string) (string, error) {
		if len(path) != 1 {
			return "", fmt.Errorf("sys: expected single key, got %v", path)
		}
		switch path[0] {
		case "timestamp":
			return time.Now().UTC().Format(time.RFC3339), nil
		case "date":
			return time.Now().UTC().Format("2006-01-02"), nil
		case "time":
			return time.Now().UTC().Format("15:04:05"), nil
		case "hostname":
			h, _ := os.Hostname()
			return h, nil
		case "platform", "os":
			return runtime.GOOS, nil
		case "arch":
			return runtime.GOARCH, nil
		case "cwd":
			wd, _ := os.Getwd()
			return wd, nil
		case "user":
			if v, ok := os.LookupEnv("USER"); ok {
				return v, nil
			}
			if v, ok := os.LookupEnv("USERNAME"); ok {
				return v, nil
			}
			return "", nil
		case "pid":
			return fmt.Sprintf("%d", os.Getpid()), nil
		case "home":
			h, _ := os.UserHomeDir()
			return h, nil
		case "tmpdir", "temp_dir":
			return os.TempDir(), nil
		case "shell":
			if v, ok := os.LookupEnv("SHELL"); ok {
				return v, nil
			}
			if v, ok := os.LookupEnv("ComSpec"); ok {
				return v, nil
			}
			return "", nil
		case "is_windows":
			return boolStr(runtime.GOOS == "windows"), nil
		case "is_linux":
			return boolStr(runtime.GOOS == "linux"), nil
		case "is_macos":
			return boolStr(runtime.GOOS == "darwin"), nil
		case "path_sep":
			if runtime.GOOS == "windows" {
				return "\\", nil
			}
			return "/", nil
		case "locale":
			return os.Getenv("LANG"), nil
		case "shell_family":
			return shellFamily(), nil
		default:
			return "{{sys." + path[0] + "}}", nil
		}
	})
}

func MapResolver(values map[string]string) Resolver {
	return ResolverFunc(func(path []string) (string, error) {
		key := path[0]
		if len(path) > 1 {
			for _, p := range path[1:] {
				key += "." + p
			}
		}
		if v, ok := values[key]; ok {
			return v, nil
		}
		return "", ErrUnresolved
	})
}

func LenientMapResolver(namespace string, values map[string]string) Resolver {
	return ResolverFunc(func(path []string) (string, error) {
		key := path[0]
		if len(path) > 1 {
			for _, p := range path[1:] {
				key += "." + p
			}
		}
		if v, ok := values[key]; ok {
			return v, nil
		}
		return "{{" + namespace + "." + key + "}}", nil
	})
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func shellFamily() string {
	if runtime.GOOS == "windows" {
		return "powershell"
	}
	return "bash"
}
