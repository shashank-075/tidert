package channelhost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

const echoSource = "../../../../pkg/channel/examples/echo"

// installEcho builds the example plugin into root/echo/version.
func installEcho(t testing.TB, root, version string) string {
	t.Helper()
	dir := filepath.Join(root, "echo", version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(echoSource, channel.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, channel.ManifestFile), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	binary := "echo"
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-o", filepath.Join(dir, binary), ".")
	build.Dir = echoSource
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return dir
}

func TestAPluginAnswersAWebhookSendsAndComesBackAfterACrash(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	sent := make(chan string, 4)
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent <- r.URL.Path + " " + r.Header.Get("Idempotency-Key") + " " + string(body)
		_, _ = w.Write([]byte(`{"id":"m-1"}`))
	}))
	defer platform.Close()

	root := t.TempDir()
	installEcho(t, root, "1.0.0")
	installed, err := channel.Catalog{Dirs: []string{root}}.Resolve("echo@1")
	if err != nil {
		t.Fatal(err)
	}
	s := NewSupervisor(installed.Manifest, nil, Options{MinBackoff: time.Millisecond})
	defer s.Stop(ctx)

	_, _, err = installed.SplitConfig(map[string]any{"api_base": platform.URL})
	if err == nil || err.Error() != "channel echo needs: webhook_secret" {
		t.Fatalf("missing secret: %v", err)
	}
	var refused *channel.Error
	if err := s.Open(ctx, channel.Instance{ID: "bad", Config: map[string]any{"api_base": "ftp://x"}}); !errors.As(err, &refused) || refused.Code != channel.CodeConfig {
		t.Fatalf("bad configuration: %v", err)
	}

	config, secrets, err := installed.SplitConfig(map[string]any{"api_base": platform.URL, "webhook_secret": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Open(ctx, channel.Instance{ID: "one", Config: config, Secrets: secrets}); err != nil {
		t.Fatal(err)
	}

	post := channel.WebhookRequest{Instance: "one", Method: "POST", Body: []byte(`{"id":"e1","from":"u1","text":"hello"}`)}
	var answer channel.WebhookResponse
	if err := s.Call(ctx, channel.MethodWebhook, post, &answer); err != nil || answer.Status != http.StatusUnauthorized || len(answer.Events) != 0 {
		t.Fatalf("unsigned post: %v %+v", err, answer)
	}
	post.Headers = map[string][]string{"X-Echo-Secret": {"s3cret"}}
	send := channel.SendParams{Instance: "one", Target: channel.Target{ChatID: "u1"}, Message: channel.Message{Type: channel.MessageText, Text: "hi"}, IdempotencyKey: "turn-1:0"}
	roundTrip := func() {
		t.Helper()
		var answer channel.WebhookResponse
		if err := s.Call(ctx, channel.MethodWebhook, post, &answer); err != nil || len(answer.Events) != 1 || answer.Events[0].Parts[0].Text != "hello" {
			t.Fatalf("webhook: %v %+v", err, answer)
		}
		var result channel.SendResult
		if err := s.Call(ctx, channel.MethodSend, send, &result); err != nil || result.MessageID != "m-1" {
			t.Fatalf("send: %v %+v", err, result)
		}
		var body struct{ To, Text string }
		got := <-sent
		if err := json.Unmarshal([]byte(got[len("/messages turn-1:0 "):]), &body); err != nil || body.To != "u1" || body.Text != "hi" {
			t.Fatalf("platform received %q", got)
		}
	}
	roundTrip()

	var unknown *channel.Error
	if err := s.Call(ctx, "a.method.of.tomorrow", struct{}{}, nil); !errors.As(err, &unknown) || unknown.Code != channel.CodeMethodNotFound {
		t.Fatalf("unknown method: %v", err)
	}

	s.mu.Lock()
	s.proc.Kill()
	s.mu.Unlock()
	time.Sleep(10 * time.Millisecond)
	// The new process has the instance again without being told.
	roundTrip()
}

func TestAUsersPluginReplacesTheShippedOne(t *testing.T) {
	t.Parallel()
	user, shipped := t.TempDir(), t.TempDir()
	write := func(root, name, version, protocol string) {
		t.Helper()
		dir := filepath.Join(root, name, version)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := "name: " + name + "\nversion: " + version + "\nprotocol: \"" + protocol + "\"\ncommand: [\"true\"]\n"
		if err := os.WriteFile(filepath.Join(dir, channel.ManifestFile), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(shipped, "whatsapp", "1.9.0", "1")
	write(shipped, "whatsapp", "2.0.0", "2")
	write(user, "whatsapp", "1.2.0", "1")
	write(user, "whatsapp", "1.10.0-rc.1", "1")
	write(user, "whatsapp", "1.10.0", "1")
	catalog := channel.Catalog{Dirs: []string{user, shipped}}

	for ref, want := range map[string]string{"whatsapp": "1.10.0", "whatsapp@1": "1.10.0", "whatsapp@1.2": "1.2.0", "whatsapp@2": "2.0.0", "whatsapp@1.9.0": "1.9.0"} {
		got, err := catalog.Resolve(ref)
		if err != nil || got.Version != want {
			t.Errorf("%s: %s %v, want %s", ref, got.Version, err, want)
		}
	}
	for _, ref := range []string{"whatsapp@3", "signal", "../etc"} {
		if _, err := catalog.Resolve(ref); err == nil {
			t.Errorf("%s: resolved", ref)
		}
	}
}

func TestAPluginOfAnotherMajorProtocolIsRefused(t *testing.T) {
	t.Parallel()
	_, err := channel.Negotiate(channel.Supported(), channel.Version{Major: channel.Protocol.Major + 1})
	if err == nil {
		t.Fatal("accepted")
	}
	got, err := channel.Negotiate(channel.Supported(), channel.Version{Major: channel.Protocol.Major, Minor: channel.Protocol.Minor + 3})
	if err != nil || got != channel.Protocol {
		t.Fatalf("a newer minor plugin: %v %v", got, err)
	}
}
