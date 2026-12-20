package server

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/tidert/tidert/runtime/internal/platform/config"
)

// Parts of the daemon log through slog's default logger. They follow the configured format, level and file too, instead
// of writing plain text of their own to stderr.
func TestInstallLogger_IsTheDefaultOfTheProcess(t *testing.T) {
	saved := slog.Default()
	t.Cleanup(func() { slog.SetDefault(saved) })

	cfg := &config.Config{}
	cfg.Logging.Format = "json"
	cfg.Logging.Level = "warn"
	cfg.Apps.Root = t.TempDir()
	dir := logStateDir(cfg)
	if dir == "" {
		t.Fatal("the test needs a log directory")
	}
	_, file := installLogger(cfg)
	if file == nil {
		t.Fatal("no log file")
	}
	defer file.Close()

	slog.Info("below the level")
	slog.Warn("index not ready", "tools", 3)

	written, err := os.ReadFile(filepath.Join(dir, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	var line struct {
		Level string `json:"level"`
		Msg   string `json:"msg"`
		Tools int    `json:"tools"`
	}
	if err := json.Unmarshal(written, &line); err != nil {
		t.Fatalf("want one JSON line, got %q: %v", written, err)
	}
	if line.Level != "WARN" || line.Msg != "index not ready" || line.Tools != 3 {
		t.Fatalf("unexpected line: %+v", line)
	}
}
