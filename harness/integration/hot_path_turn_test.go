package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm/logger"

	"github.com/tidert/tidert/harness/hostwire"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/config"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/models"
	"github.com/tidert/tidert/runtime/pkg/harness/harnesstest/server"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

const hotPathSettle = 3 * time.Second

// hotPathRig is a daemon with one LLM worker, the hot-path app and a recorder of
// every SQL statement the request path sends.
type hotPathRig struct {
	d        *server.Daemon
	base     string
	recorder *sqlRecorder
	source   string
}

func newHotPathRig(t *testing.T, publicAPI bool) *hotPathRig {
	t.Helper()
	if testing.Short() {
		t.Skip("builds and starts a worker")
	}
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"done\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(llm.Close)

	home := t.TempDir()
	worker := filepath.Join(home, "tide-worker-llm")
	if out, err := exec.Command("go", "build", "-o", worker, "github.com/tidert/tidert/runtime/cmd/tide-worker-llm").CombinedOutput(); err != nil {
		t.Fatalf("build worker: %v\n%s", err, out)
	}
	t.Setenv("HOME", home)
	t.Setenv("TIDE_DATA_DIR", home)
	source := filepath.Join(home, "src", "hot-path")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "app.yaml"), []byte(fmt.Sprintf(hotPathApp, llm.URL)), 0o644); err != nil {
		t.Fatal(err)
	}
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	cfg := config.Defaults()
	cfg.Server.Host, cfg.Server.Port = "127.0.0.1", port
	cfg.Database.DSN = filepath.Join(home, "d.db")
	if admin := os.Getenv("TIDE_HOT_PATH_PG_DSN"); admin != "" {
		cfg.Database.Driver, cfg.Database.DSN = "postgres", hotPathPostgres(t, admin)
	}
	cfg.Sessions.Root = filepath.Join(home, "sessions")
	cfg.Apps.Root = filepath.Join(home, "apps")
	cfg.Background.Manage = false
	cfg.Logging.Level = "error"
	if lvl := os.Getenv("TIDE_HOT_PATH_LOG"); lvl != "" {
		cfg.Logging.Level = lvl
	}
	cfg.Workers.Embeddings.Count = 0
	cfg.Workers.LLM.Count = 1
	cfg.Workers.LLM.BinaryPath = worker
	cfg.Workers.LLM.GatewayURL = llm.URL + "/v1"
	cfg.Workers.LLM.StartTimeout = 30 * time.Second
	cfg.PublicAPI.Enabled = publicAPI
	d, err := server.Build(&cfg, hostwire.Build)
	if err != nil {
		t.Fatal(err)
	}
	recorder := &sqlRecorder{Interface: logger.Discard}
	d.DB().Config.Logger = recorder
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- d.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(20 * time.Second):
		}
	})
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	ready := time.Now().Add(60 * time.Second)
	for {
		if res, err := http.Get(base + "/ready"); err == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK && d.LLM() != nil {
				break
			}
		}
		if time.Now().After(ready) {
			t.Fatal("daemon not ready")
		}
		time.Sleep(50 * time.Millisecond)
	}
	return &hotPathRig{d: d, base: base, recorder: recorder, source: source}
}

// call sends one JSON request with the given headers and decodes the answer into out.
func (g *hotPathRig) call(t *testing.T, method, path string, headers map[string]string, body any, out any) {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, g.base+path, rdr)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		var problem bytes.Buffer
		_, _ = problem.ReadFrom(res.Body)
		t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, problem.String())
	}
	if out != nil {
		_ = json.NewDecoder(res.Body).Decode(out)
	}
}

// publishedKey installs the hot-path agent as its owner, publishes it in a project
// and returns a secret key of that project: what a product does before its first call.
func (g *hotPathRig) publishedKey(t *testing.T) string {
	t.Helper()
	owner := map[string]string{"X-User-ID": "anna"}
	g.call(t, http.MethodPost, "/api/apps/install", owner, map[string]any{"source": g.source}, nil)
	g.call(t, http.MethodPut, "/api/apps/hot-path/byok", owner, map[string]any{"enabled": true}, nil)
	var project struct {
		ID string `json:"id"`
	}
	g.call(t, http.MethodPost, "/api/published-projects", owner, map[string]any{"name": "shop"}, &project)
	g.call(t, http.MethodPatch, "/api/published-projects/"+project.ID, owner, map[string]any{"enabled": true, "agents": []string{"hot-path"}}, nil)
	var key struct {
		Key string `json:"key"`
	}
	g.call(t, http.MethodPost, "/api/published-projects/"+project.ID+"/keys", owner, map[string]any{"kind": "sk"}, &key)
	return key.Key
}

func TestHotPath_ATurnSendsNothingToTheDatabase(t *testing.T) {
	g := newHotPathRig(t, false)
	d := g.d
	user := "anna"
	send := func(method, path string, body any, out any) {
		t.Helper()
		g.call(t, method, path, map[string]string{"X-User-ID": user}, body, out)
	}
	post := func(path string, body any, out any) {
		t.Helper()
		send(http.MethodPost, path, body, out)
	}
	post("/api/apps/install", map[string]any{"source": g.source}, nil)
	send(http.MethodPut, "/api/apps/hot-path/byok", map[string]any{"enabled": true}, nil)

	turn := func() {
		t.Helper()
		var made struct {
			SessionID string `json:"session_id"`
		}
		post("/api/apps/hot-path/sessions", map[string]any{}, &made)
		ended := make(chan struct{}, 1)
		var seen []string
		var seenMu sync.Mutex
		sub, err := d.SessionStore().Subscribe(made.SessionID, func(ev sessionstore.Event) {
			seenMu.Lock()
			seen = append(seen, string(ev.Type))
			seenMu.Unlock()
			if ev.Type == sessionstore.EventTurnEnded {
				select {
				case ended <- struct{}{}:
				default:
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Cancel()
		post("/api/apps/hot-path/sessions/"+made.SessionID+"/messages", map[string]any{"content": "hi"}, nil)
		select {
		case <-ended:
		case <-time.After(30 * time.Second):
			seenMu.Lock()
			defer seenMu.Unlock()
			t.Fatalf("the turn did not end; events: %v", seen)
		}
	}
	for range 3 {
		turn()
	}
	if err := d.DB().Model(&models.App{}).Where("app_id = ?", "hot-path").Update("legacy_public", true).Error; err != nil {
		t.Fatal(err)
	}
	d.ForgetApp("hot-path")
	for i := range 5 {
		user = fmt.Sprintf("newcomer-%d", i)
		post("/api/apps/hot-path/join", nil, nil)
	}
	time.Sleep(hotPathSettle + 2*time.Second)
	g.recorder.record(true)
	for i := range 5 {
		user = fmt.Sprintf("newcomer-%d", i)
		turn()
	}
	time.Sleep(hotPathSettle + time.Second)
	if sent := g.recorder.record(false); len(sent) > 0 {
		t.Fatalf("the first turns of 5 new users sent %d statements to the database:\n%s", len(sent), strings.Join(sent, "\n"))
	}
}

// The public API is the path products use: a project key, an end user named by
// Runtime-User, POST /v1/conversations with wait. A turn there must not reach the
// database either: the key, its project, the end user and the conversation's owner
// are known before the turn starts.
func TestHotPath_APublicAPITurnSendsNothingToTheDatabase(t *testing.T) {
	g := newHotPathRig(t, true)
	key := g.publishedKey(t)
	converse := func(user string) {
		t.Helper()
		var out struct {
			Status string `json:"status"`
		}
		g.call(t, http.MethodPost, "/v1/conversations", map[string]string{"Authorization": "Bearer " + key, "Runtime-User": user},
			map[string]any{"agent": "hot-path", "message": "hi", "wait": 30}, &out)
		if out.Status != "completed" {
			t.Fatalf("the turn for %s ended %q", user, out.Status)
		}
	}
	// Each end user is seen once before the measure: their first sight may write them down.
	for i := range 5 {
		converse(fmt.Sprintf("customer-%d", i))
	}
	g.recorder.watchWrites(true)
	time.Sleep(hotPathSettle + 2*time.Second)
	g.recorder.record(true)
	for i := range 5 {
		converse(fmt.Sprintf("customer-%d", i))
	}
	time.Sleep(hotPathSettle + time.Second)
	writes := g.recorder.watchWrites(false)
	if sent := g.recorder.record(false); len(sent) > 0 {
		t.Fatalf("5 public API turns sent %d statements to the database:\n%s\n\nwrites since the first turns (any of them may have emptied a cache):\n%s",
			len(sent), strings.Join(sent, "\n"), strings.Join(writes, "\n"))
	}
}

func hotPathPostgres(t *testing.T, admin string) string {
	t.Helper()
	conn, err := sql.Open("pgx", admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	name := fmt.Sprintf("hot_path_%d", time.Now().UnixNano())
	if _, err := conn.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if c, err := sql.Open("pgx", admin); err == nil {
			_, _ = c.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
			c.Close()
		}
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}
