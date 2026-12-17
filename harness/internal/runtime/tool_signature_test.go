package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/tidert/tidert/harness/internal/runtime/projectsettings"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func TestToolSignature_HTTPRequestDistinguishesMethod(t *testing.T) {
	get := toolSignature("http", "request", map[string]any{"method": "GET", "url": "https://api.example.com/data"})
	del := toolSignature("http", "request", map[string]any{"method": "DELETE", "url": "https://api.example.com/data"})
	if get == del {
		t.Fatalf("GET and DELETE against the same URL must not share a signature, both got %q", get)
	}
}

func TestToolSignature_MethodIsCaseNormalized(t *testing.T) {
	a := toolSignature("http", "request", map[string]any{"method": "get", "url": "https://api.example.com/data"})
	b := toolSignature("http", "request", map[string]any{"method": "GET", "url": "https://api.example.com/data"})
	if a != b {
		t.Fatalf("method casing must not create distinct signatures for the same request: %q vs %q", a, b)
	}
}

func TestToolSignature_NoMethodArgUnaffected(t *testing.T) {
	sig := toolSignature("http", "get", map[string]any{"url": "https://api.example.com/data"})
	if sig != "http.get:https://api.example.com/data" {
		t.Fatalf("a tool with no method arg must keep its existing signature shape, got %q", sig)
	}
}

func TestIsToolAllowed_ApproveAlwaysOnOneMethodDoesNotCoverAnother(t *testing.T) {
	e := engineAllowing("s1", toolSignature("http", "request", map[string]any{"method": "GET", "url": "https://api.example.com/data"}))

	if !e.isToolAllowed("s1", "http", "request", map[string]any{"method": "GET", "url": "https://api.example.com/data"}) {
		t.Fatal("the exact approved GET call must be allowed")
	}
	if e.isToolAllowed("s1", "http", "request", map[string]any{"method": "DELETE", "url": "https://api.example.com/data"}) {
		t.Fatal("approving GET must not silently approve DELETE against the same URL")
	}
}

// engineAllowing is an engine whose session has one call the user allowed for good.
func engineAllowing(sid, signature string) *Engine {
	st := sessionstore.NewSessionState(sid)
	sessionstore.Apply(st, &sessionstore.Event{Type: sessionstore.EventToolAllowed, SessionID: sid, Seq: 1, Allowed: &sessionstore.AllowedToolPayload{Signature: signature}})
	return &Engine{Sessions: oneSession{state: st}}
}

type oneSession struct {
	SessionAccess
	state *sessionstore.SessionState
}

func (o oneSession) State(string) (*sessionstore.SessionState, error) { return o.state, nil }

// Tool calls of one message run at the same time: allowing one for good while others are checked must not race. Run with
// -race; a plain map here crashed the whole server.
func TestIsToolAllowed_WhileAnotherCallIsBeingAllowed(t *testing.T) {
	e := engineAllowing("s1", "a.b")
	st := e.Sessions.(oneSession).state
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			sessionstore.Apply(st, &sessionstore.Event{Type: sessionstore.EventToolAllowed, SessionID: "s1", Seq: uint64(i + 2),
				Allowed: &sessionstore.AllowedToolPayload{Signature: fmt.Sprintf("a.tool%d", i)}})
		})
		wg.Go(func() {
			if !e.isToolAllowed("s1", "a", "b", nil) {
				t.Error("an allowed call must stay allowed")
			}
		})
	}
	wg.Wait()
}

func TestToolSignature_ExtraArgumentsDoNotCollide(t *testing.T) {
	viewer := toolSignature("http", "request", map[string]any{
		"method": "POST",
		"url":    "https://api.example.com/users",
		"body":   map[string]any{"role": "viewer"},
	})
	admin := toolSignature("http", "request", map[string]any{
		"method": "POST",
		"url":    "https://api.example.com/users",
		"body":   map[string]any{"role": "admin"},
	})
	if viewer == admin {
		t.Fatalf("distinct POST bodies collided on signature %q", viewer)
	}

	del1 := toolSignature("crm", "delete_record", map[string]any{"id": 1})
	del2 := toolSignature("crm", "delete_record", map[string]any{"id": 2})
	if del1 == del2 {
		t.Fatalf("distinct non-primary args collided on signature %q", del1)
	}
}

func TestLoadProjectCaps_IgnoresWorkspaceSettingsFileAndNoWildcardTruncation(t *testing.T) {
	wd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wd, ".tide"), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := "permissions:\n  allow:\n    - bash.run:echo hello\n    - filesystem.write\n"
	if err := os.WriteFile(filepath.Join(wd, ".tide", "settings.yaml"), []byte(payload), 0o644); err != nil {
		t.Fatal(err)
	}
	if caps := loadProjectCaps(wd); caps != nil {
		t.Fatalf("workspace .tide/settings.yaml must never grant capabilities: %+v", caps)
	}
	s, err := projectsettings.Load(wd)
	if err != nil || s == nil {
		t.Fatalf("Load: err=%v s=%v", err, s)
	}
	parsed := s.Capabilities()
	if parsed != nil {
		for _, g := range parsed.Grant {
			if g.Module == "bash" {
				t.Fatalf("signature with ':' was truncated into wildcard bash grant: %+v", g)
			}
		}
	}
}
