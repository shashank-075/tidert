package channel

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

// HostFunc answers the calls of a plugin. A nil one refuses them all.
type HostFunc = Handler

// Process is a running plugin seen from the host.
type Process struct {
	Info  InitializeResult
	conn  *Conn
	cmd   *exec.Cmd
	stdin io.Closer
	exit  chan struct{}
}

// The variables a plugin inherits. Secrets reach it through instance.open only.
var inherited = []string{"PATH", "HOME", "TMPDIR", "TMP", "TEMP", "LANG", "LC_ALL", "TZ", "SSL_CERT_FILE", "SSL_CERT_DIR", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "SystemRoot"}

// Launch starts the plugin of a manifest and agrees on a protocol version with it.
func Launch(ctx context.Context, m Manifest, host HostFunc, log *slog.Logger) (*Process, error) {
	if log == nil {
		log = slog.Default()
	}
	name := m.Command[0]
	if strings.ContainsAny(name, `/\`) && !filepath.IsAbs(name) {
		name = filepath.Join(m.Dir, name)
	}
	cmd := exec.Command(name, m.Command[1:]...)
	cmd.Dir = m.Dir
	cmd.Env = []string{}
	for _, key := range inherited {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, outWriter := io.Pipe()
	cmd.Stdout = outWriter
	logs, logWriter := io.Pipe()
	cmd.Stderr = logWriter
	// A child of the plugin that keeps a pipe open must not keep Wait waiting.
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("channel %s: cannot start: %w", m.Name, err)
	}
	p := &Process{cmd: cmd, stdin: stdin, exit: make(chan struct{})}
	safego.Go("channel.logs", func() { forwardLogs(logs, log.With("channel", m.Name)) })
	safego.Go("channel.wait", func() {
		defer close(p.exit)
		err := cmd.Wait()
		_ = outWriter.Close()
		_ = logWriter.Close()
		if err != nil {
			log.Warn("channel: plugin exited", "channel", m.Name, "err", err.Error())
		}
	})
	p.conn = NewConn(context.WithoutCancel(ctx), stdout, stdin, host)

	if err := p.Call(ctx, MethodInitialize, InitializeParams{Protocols: Supported()}, &p.Info); err != nil {
		p.Kill()
		return nil, fmt.Errorf("channel %s: %w", m.Name, err)
	}
	if p.Info.Name != m.Name {
		p.Kill()
		return nil, fmt.Errorf("channel %s: the program calls itself %q", m.Name, p.Info.Name)
	}
	if _, err := Negotiate(Supported(), p.Info.Protocol); err != nil {
		p.Kill()
		return nil, fmt.Errorf("channel %s: %w", m.Name, err)
	}
	return p, nil
}

func (p *Process) Call(ctx context.Context, method string, params, out any) error {
	return p.conn.Call(ctx, method, params, out)
}

// Done is closed when the plugin stops answering.
func (p *Process) Done() <-chan struct{} { return p.conn.Done() }

// Stop asks the plugin to leave, and kills it if it has not by the time ctx ends.
func (p *Process) Stop(ctx context.Context) {
	_ = p.conn.Call(ctx, MethodShutdown, json.RawMessage("{}"), nil)
	_ = p.stdin.Close()
	select {
	case <-p.exit:
	case <-ctx.Done():
		p.Kill()
	}
}

// Kill ends the plugin now.
func (p *Process) Kill() {
	_ = p.cmd.Process.Kill()
	<-p.exit
}

func forwardLogs(r io.Reader, log *slog.Logger) {
	lines := bufio.NewScanner(r)
	lines.Buffer(make([]byte, 64<<10), 1<<20)
	for lines.Scan() {
		log.Info("channel: plugin log", "line", lines.Text())
	}
	// A line too long for the scanner must not block the plugin.
	_, _ = io.Copy(io.Discard, r)
}
