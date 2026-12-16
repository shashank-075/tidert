package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tidert/tidert/harness/hostwire"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/config"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/server"
)

// deskRuntime is a real runtime with the library-desk app installed, talked to
// over HTTP as one user.
type deskRuntime struct {
	t     *testing.T
	d     *server.Daemon
	model *scriptedModel
	base  string
	user  string
	sid   string
	stop  func()
}

// startDesk runs the app made of files (app.yaml and what it ships) on the data
// kept in home, so a second start finds what the first one saved.
func startDesk(t *testing.T, home string, model *scriptedModel, files map[string]string, setup ...func(*config.Config)) *deskRuntime {
	t.Helper()
	t.Setenv("TIDE_EGRESS_GUARD", "0")
	t.Setenv("TIDE_DATA_DIR", home)
	source := filepath.Join(home, "src", "library-desk")
	for name, text := range files {
		path := filepath.Join(source, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	cfg := config.Defaults()
	cfg.Server.Host, cfg.Server.Port = "127.0.0.1", port
	cfg.Database.DSN = filepath.Join(home, "d.db")
	cfg.Sessions.Root = filepath.Join(home, "sessions")
	cfg.Apps.Root, cfg.Apps.Install = filepath.Join(home, "apps"), []string{source}
	cfg.Background.Manage = false
	cfg.Logging.Level = "error"
	cfg.Workers.Embeddings.Count, cfg.Workers.Tokenizer.Count = 0, 0
	for _, f := range setup {
		f(&cfg)
	}
	d, err := server.Build(&cfg, hostwire.Build)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = d.Start(ctx)
	}()
	x := &deskRuntime{t: t, d: d, model: model, base: fmt.Sprintf("http://127.0.0.1:%d", port), user: "ada"}
	x.stop = func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(20 * time.Second):
		}
	}
	t.Cleanup(x.stop)
	for until := time.Now().Add(60 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if res, err := http.Get(x.base + "/health"); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK && d.LLM() != nil {
				break
			}
		}
		if time.Now().After(until) {
			t.Fatal("daemon not ready")
		}
	}
	x.send("PUT", "/api/apps/library-desk/byok", map[string]any{"enabled": true})
	x.open("ada")
	return x
}

// open starts a conversation as user; the next calls are made in it.
func (x *deskRuntime) open(user string) {
	x.t.Helper()
	x.user = user
	x.sid, _ = x.send("POST", "/api/apps/library-desk/sessions", map[string]any{})["session_id"].(string)
}

func (x *deskRuntime) send(method, path string, body any) map[string]any {
	x.t.Helper()
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, x.base+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-ID", x.user)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	defer res.Body.Close()
	out := map[string]any{}
	b, _ := io.ReadAll(res.Body)
	_ = json.Unmarshal(b, &out)
	if res.StatusCode >= 300 {
		x.t.Fatalf("%s: %d %s", path, res.StatusCode, b)
	}
	return out
}

func (x *deskRuntime) say(body map[string]any) {
	x.t.Helper()
	x.send("POST", "/api/apps/library-desk/sessions/"+x.sid+"/messages", body)
}

// idle waits for the turn to end.
func (x *deskRuntime) idle() {
	x.t.Helper()
	for until := time.Now().Add(30 * time.Second); x.d.IsSessionRunning(x.sid); time.Sleep(20 * time.Millisecond) {
		if time.Now().Before(until) {
			continue
		}
		st, _ := x.d.SessionStore().State(x.sid)
		last := ""
		if msgs := st.Snapshot().Messages; len(msgs) > 0 {
			last = msgs[len(msgs)-1].Role + ":" + msgs[len(msgs)-1].Content
		}
		var asks []string
		for _, a := range st.Snapshot().Approvals {
			asks = append(asks, a.Kind+"/"+a.Status+"/"+a.ToolName+"/"+a.Reason)
		}
		x.t.Fatalf("the turn did not end; model asked %d times; approvals %q; last %q", x.model.count(), asks, last[:min(300, len(last))])
	}
}

// turn sends a message, waits for the answer and returns the tools the model was given last.
func (x *deskRuntime) turn(body map[string]any) []string {
	x.t.Helper()
	before := x.model.count()
	x.say(body)
	for until := time.Now().Add(30 * time.Second); x.model.count() == before; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(until) {
			x.t.Fatal("the model was not asked")
		}
	}
	x.idle()
	return toolNames(x.model.last(x.t))
}
