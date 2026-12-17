package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type officeConverter struct {
	bin      string
	cacheDir string
	logger   *slog.Logger
	timeout  time.Duration

	sem chan struct{}

	mu       sync.Mutex
	inflight map[string]struct{}
	failed   map[string]time.Time
	queued   int
	maxQueue int
}

type convResult int

const (
	convReady convResult = iota
	convPending
	convBusy
	convError
	convUnavailable
)

var officeExts = map[string]bool{
	".pptx": true, ".ppt": true, ".odp": true,
	".docx": true, ".doc": true, ".odt": true, ".rtf": true,
	".xlsx": true, ".xls": true, ".ods": true,
}

func newOfficeConverter(cacheDir string, logger *slog.Logger) *officeConverter {
	bin := ""
	for _, name := range []string{"soffice", "libreoffice"} {
		if p, err := exec.LookPath(name); err == nil {
			bin = p
			break
		}
	}
	_ = os.MkdirAll(cacheDir, 0o755)
	return &officeConverter{
		bin:      bin,
		cacheDir: cacheDir,
		logger:   logger,
		timeout:  60 * time.Second,
		sem:      make(chan struct{}, 2),
		inflight: map[string]struct{}{},
		failed:   map[string]time.Time{},
		maxQueue: 16,
	}
}

func (c *officeConverter) available() bool { return c != nil && c.bin != "" }

func convertibleToPDF(name string) bool {
	return officeExts[strings.ToLower(filepath.Ext(name))]
}

func (c *officeConverter) cacheKey(abs string, fi os.FileInfo) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d", abs, fi.ModTime().UnixNano(), fi.Size())))
	return hex.EncodeToString(h[:])
}

func (c *officeConverter) pdfPath(key string) string {
	return filepath.Join(c.cacheDir, key+".pdf")
}

func (c *officeConverter) request(abs string, fi os.FileInfo) (string, convResult) {
	if !c.available() {
		return "", convUnavailable
	}
	key := c.cacheKey(abs, fi)
	out := c.pdfPath(key)
	if st, err := os.Stat(out); err == nil && st.Size() > 0 {
		return out, convReady
	}

	c.mu.Lock()
	if _, running := c.inflight[key]; running {
		c.mu.Unlock()
		return "", convPending
	}
	if t, ok := c.failed[key]; ok {
		if time.Since(t) < 30*time.Second {
			c.mu.Unlock()
			return "", convError
		}
		delete(c.failed, key)
	}
	if c.queued >= c.maxQueue {
		c.mu.Unlock()
		return "", convBusy
	}
	c.inflight[key] = struct{}{}
	c.queued++
	c.mu.Unlock()

	safego.Go("server.run", func() { c.run(key, abs, out) })
	return "", convPending
}

func (c *officeConverter) run(key, src, out string) {
	defer func() {
		c.mu.Lock()
		delete(c.inflight, key)
		c.queued--
		c.mu.Unlock()
	}()

	c.sem <- struct{}{}
	defer func() { <-c.sem }()

	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()

	tmp, err := os.MkdirTemp(c.stagingBase(), "conv-")
	if err != nil {
		c.markFailed(key, err, nil)
		return
	}
	defer os.RemoveAll(tmp)

	staged := filepath.Join(tmp, "input"+strings.ToLower(filepath.Ext(src)))
	if err := copyFileContents(src, staged); err != nil {
		c.markFailed(key, err, nil)
		return
	}

	profile := "-env:UserInstallation=file://" + filepath.Join(tmp, "profile")
	cmd := exec.CommandContext(ctx, c.bin,
		"--headless", "--norestore", "--nolockcheck", "--nodefault",
		profile, "--convert-to", "pdf", "--outdir", tmp, staged)
	if outb, err := cmd.CombinedOutput(); err != nil {
		c.markFailed(key, err, outb)
		return
	}

	produced := filepath.Join(tmp, "input.pdf")
	data, err := os.ReadFile(produced)
	if err != nil {
		c.markFailed(key, err, nil)
		return
	}
	tmpOut := out + ".tmp"
	if err := os.WriteFile(tmpOut, data, 0o644); err != nil {
		c.markFailed(key, err, nil)
		return
	}
	if err := os.Rename(tmpOut, out); err != nil {
		_ = os.Remove(tmpOut)
		c.markFailed(key, err, nil)
	}
}

func (d *Daemon) serveOfficePDF(w http.ResponseWriter, r *http.Request, abs string, fi os.FileInfo) {
	if !convertibleToPDF(abs) {
		writeError(w, http.StatusBadRequest, "not_convertible", "not an office document")
		return
	}
	path, status := d.officeConverter.request(abs, fi)
	switch status {
	case convReady:
		f, err := os.Open(path)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "workspace_error", err.Error())
			return
		}
		defer f.Close()
		name := filepath.Base(abs) + ".pdf"
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", formatContentDisposition("inline", name))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		http.ServeContent(w, r, name, fi.ModTime(), f)
	case convPending:
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "converting"})
	case convBusy:
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "busy"})
	case convError:
		writeJSON(w, http.StatusBadGateway, map[string]any{"status": "failed"})
	default:
		writeJSON(w, http.StatusNotImplemented, map[string]any{"status": "unavailable"})
	}
}

func (c *officeConverter) markFailed(key string, err error, out []byte) {
	if c.logger != nil {
		c.logger.Warn("office->pdf conversion failed", "err", err, "soffice_out", strings.TrimSpace(string(out)))
	}
	c.mu.Lock()
	c.failed[key] = time.Now()
	c.mu.Unlock()
}

func (c *officeConverter) stagingBase() string {
	if strings.Contains(c.bin, "/snap/") {
		if home, err := os.UserHomeDir(); err == nil {
			d := filepath.Join(home, "tide-office-tmp")
			if os.MkdirAll(d, 0o755) == nil {
				return d
			}
		}
	}
	return os.TempDir()
}

func copyFileContents(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
