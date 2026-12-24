package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"github.com/tidert/tidert/runtime/internal/application/background/channels"
	"github.com/tidert/tidert/runtime/internal/platform/config"
	"github.com/tidert/tidert/runtime/internal/platform/procattr"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var backgroundStopGrace = 10 * time.Second

func defaultOpsTokenPath() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".tide", "bg-ops.token")
	}
	return filepath.Join(".tide", "bg-ops.token")
}

func loadOrCreateOpsToken(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		tok := strings.TrimSpace(string(b))
		if tok != "" {
			return tok, nil
		}
	}
	raw := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return "", err
	}
	tok := base64.RawURLEncoding.EncodeToString(raw)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return loadOrCreateOpsToken(path)
		}
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(tok); err != nil {
		return "", err
	}
	return tok, nil
}

func (d *Daemon) startBackgroundSupervisor(ctx context.Context) {
	bg := d.cfg.Background
	if !bg.Manage {
		return
	}
	if bg.OpsToken == "" && os.Getenv("TIDE_BG_OPS_TOKEN") == "" {
		tok, err := loadOrCreateOpsToken(defaultOpsTokenPath())
		if err != nil {
			d.logger.Error("background: could not provision an ops token; /ops/* will run unauthenticated", slog.String("err", err.Error()))
		} else {
			d.cfg.Background.OpsToken = tok
			_ = os.Setenv("TIDE_BG_OPS_TOKEN", tok)
			bg = d.cfg.Background
		}
	}
	binary := bg.Binary
	if binary == "" {
		if exe, err := os.Executable(); err == nil {
			binary = filepath.Join(filepath.Dir(exe), "tide-background")
		}
	}
	if binary == "" {
		d.logger.Warn("background: manage enabled but no binary resolved")
		return
	}
	if _, err := os.Stat(binary); err != nil {
		d.logger.Warn("background: managed binary not found",
			slog.String("path", binary), slog.String("err", err.Error()))
		return
	}

	opsURL := bg.OpsURL
	if strings.TrimSpace(opsURL) == "" {
		opsURL = config.DefaultBackgroundOpsURL
	}
	env := append(os.Environ(),
		"TIDE_BG_HTTP_ADDR="+hostPort(opsURL, "127.0.0.1:8090"),
		fmt.Sprintf("TIDE_BG_DAEMON_URL=http://127.0.0.1:%d", d.cfg.Server.Port),
		"TIDE_BG_APPS_DIR="+d.cfg.Apps.Root,
	)
	env = append(env, fmt.Sprintf("%s=%t", channels.PluginsEnv, channels.Plugins.Enabled()))
	if bg.PublicURL != "" {
		env = append(env, "TIDE_BG_PUBLIC_URL="+bg.PublicURL)
	}
	if bg.PauseAfterFailures != 0 {
		env = append(env, fmt.Sprintf("TIDE_BG_PAUSE_AFTER_FAILURES=%d", bg.PauseAfterFailures))
	}
	if bg.TestTriggerTTL != 0 {
		env = append(env, fmt.Sprintf("TIDE_BG_TEST_TRIGGER_TTL_SEC=%d", int(bg.TestTriggerTTL.Seconds())))
	}
	if os.Getenv("TIDE_BG_DB_DSN") == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dbPath := filepath.Join(home, ".tide", "tide-background.db")
			_ = os.MkdirAll(filepath.Dir(dbPath), 0o755)
			env = append(env, "TIDE_BG_DB_DSN="+dbPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
		}
	}
	if bg.ServiceJWT != "" {
		env = append(env, "TIDE_BG_SERVICE_JWT="+bg.ServiceJWT)
	}
	if bg.OpsToken != "" {
		env = append(env, "TIDE_BG_OPS_TOKEN="+bg.OpsToken)
	}
	healthURL := strings.TrimRight(opsURL, "/") + "/healthz"

	safego.Go("server.superviseBackground", func() { d.superviseBackground(ctx, binary, env, healthURL) })
}

func (d *Daemon) superviseBackground(ctx context.Context, binary string, env []string, healthURL string) {
	backoff := time.Second
	const maxBackoff = 30 * time.Second
	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, binary)
		cmd.Cancel = func() error {
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				return cmd.Process.Kill()
			}
			return nil
		}
		cmd.WaitDelay = backgroundStopGrace
		cmd.Env = env
		procattr.DieWithParent(cmd)
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr

		start := time.Now()
		if err := cmd.Start(); err != nil {
			d.logger.Error("background: spawn failed", slog.String("err", err.Error()))
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff, maxBackoff)
			continue
		}
		d.logger.Info("background: service started (managed)", slog.Int("pid", cmd.Process.Pid))

		hctx, hcancel := context.WithCancel(ctx)
		safego.Go("server.watchBackgroundHealth", func() { d.watchBackgroundHealth(hctx, cmd, healthURL) })
		waitErr := cmd.Wait()
		hcancel()

		if ctx.Err() != nil {
			return
		}
		d.logger.Warn("background: service exited, restarting",
			slog.String("err", errString(waitErr)), slog.Duration("uptime", time.Since(start)))
		if time.Since(start) > 30*time.Second {
			backoff = time.Second
		}
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff, maxBackoff)
	}
}

func (d *Daemon) watchBackgroundHealth(ctx context.Context, cmd *exec.Cmd, healthURL string) {
	if !strings.HasSuffix(healthURL, "/healthz") {
		return
	}
	if !sleepCtx(ctx, 15*time.Second) {
		return
	}
	client := &http.Client{Timeout: 4 * time.Second}
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	fails := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			resp, err := client.Get(healthURL)
			ok := err == nil && resp.StatusCode == http.StatusOK
			if resp != nil {
				resp.Body.Close()
			}
			if ok {
				fails = 0
				continue
			}
			fails++
			if fails >= 3 {
				d.logger.Warn("background: unhealthy, killing to trigger restart", slog.Int("fails", fails))
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
				}
				return
			}
		}
	}
}

func hostPort(rawURL, fallback string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return fallback
	}
	return u.Host
}

func nextBackoff(cur, max time.Duration) time.Duration {
	n := cur * 2
	if n > max {
		return max
	}
	return n
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}

func errString(err error) string {
	if err == nil {
		return "clean exit"
	}
	return err.Error()
}
