package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const DefaultDaemonURL = "http://127.0.0.1:8000"

const EnvDaemonURL = "TIDE_URL"

func Discover() string {
	if u := strings.TrimSpace(os.Getenv(EnvDaemonURL)); u != "" {
		return u
	}
	if u := fromPortFile(); u != "" {
		return u
	}
	if u := fromDaemonConfig(); u != "" {
		return u
	}
	return DefaultDaemonURL
}

func fromPortFile() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(home, ".tide", "daemon.json"))
	if err != nil {
		return ""
	}
	var f struct {
		Host string `json:"host"`
		Port int    `json:"port"`
		PID  int    `json:"pid"`
	}
	if json.Unmarshal(raw, &f) != nil || f.Port <= 0 || f.PID <= 0 || !processAlive(f.PID) {
		return ""
	}
	return "http://" + net.JoinHostPort(localHost(f.Host), strconv.Itoa(f.Port))
}

func localHost(host string) string {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	switch host {
	case "", "0.0.0.0", "::":
		return "127.0.0.1"
	}
	return host
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

func expandEnv(v string) string {
	return envRef.ReplaceAllStringFunc(v, func(ref string) string {
		m := envRef.FindStringSubmatch(ref)
		if got := os.Getenv(m[1]); got != "" {
			return got
		}
		return m[3]
	})
}

func fromDaemonConfig() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(home, ".tide", "config.yaml"))
	if err != nil {
		return ""
	}
	var cfg struct {
		Server struct {
			Host any `yaml:"host"`
			Port any `yaml:"port"`
		} `yaml:"server"`
	}
	if yaml.Unmarshal(raw, &cfg) != nil {
		return ""
	}
	value := func(v any, env string) string {
		if got := strings.TrimSpace(os.Getenv(env)); got != "" {
			return got
		}
		if v == nil {
			return ""
		}
		return strings.TrimSpace(expandEnv(fmt.Sprint(v)))
	}
	host := value(cfg.Server.Host, "TIDE_SERVER__HOST")
	port := value(cfg.Server.Port, "TIDE_SERVER__PORT")
	if port == "" {
		return ""
	}
	return "http://" + net.JoinHostPort(localHost(host), port)
}

func DiscoverAndPing(ctx context.Context, timeout time.Duration) (string, error) {
	url := Discover()
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	c, err := New(Options{BaseURL: url})
	if err != nil {
		return url, fmt.Errorf("discover: %w", err)
	}
	if err := c.Ping(probeCtx); err != nil {
		return url, &DaemonUnreachableError{URL: url, Cause: err}
	}
	return url, nil
}

type DaemonUnreachableError struct {
	URL   string
	Cause error
}

func (e *DaemonUnreachableError) Error() string {
	return fmt.Sprintf("daemon unreachable at %s : %v", e.URL, e.Cause)
}

func (e *DaemonUnreachableError) Unwrap() error { return e.Cause }

func IsUnreachable(err error) bool {
	var target *DaemonUnreachableError
	return errors.As(err, &target)
}
