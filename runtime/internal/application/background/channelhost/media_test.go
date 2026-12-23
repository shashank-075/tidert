package channelhost

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

func TestReceivedFilesReachTheTurn(t *testing.T) {
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/media/photo", "/media/note", "/media/silence":
			_, _ = io.WriteString(w, "bytes of "+r.URL.Path)
		case "/media/down":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer platform.Close()
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Runtime-User") != "u1" || r.Header.Get("Authorization") != "Bearer sk" {
			t.Errorf("%s without the key or the user", r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/v1/files":
			_ = json.NewEncoder(w).Encode(Attachment{Hash: string(body), MIME: r.Header.Get("Content-Type"), Name: r.URL.Query().Get("name"), Size: int64(len(body))})
		case strings.HasSuffix(string(body), "silence"):
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":"transcription_unavailable","message":"none","retryable":true}}`)
		case r.URL.Query().Get("agent") == "helper":
			_, _ = io.WriteString(w, `{"text":" book the hotel "}`)
		}
	}))
	defer runtime.Close()

	root, tmp := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", tmp)
	installEcho(t, root, "1.0.0")
	h := NewHost(newStore(t), channel.Catalog{Dirs: []string{root}}, fakePeople{}, NewAPI(runtime.URL, func(string) string { return "sk" }), Settings{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	spec := InstanceSpec{ID: "one", App: "helper", Channel: "echo@1"}
	if err := h.Open(ctx, spec, map[string]any{"api_base": platform.URL, "webhook_secret": "s"}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.CloseInstance(context.Background(), "one") }()
	_, plugin, _ := h.instance("one")
	read := func(limit int64, parts ...channel.Part) (string, []Attachment, error) {
		return h.read(ctx, spec, plugin, limit, Person{UserID: "u1"}, channel.Event{Parts: parts})
	}
	photo := channel.Part{Type: channel.PartImage, Ref: "photo", MIME: "image/png", Name: "stage.png", Size: 20}

	text, files, err := read(0, channel.Part{Type: channel.PartText, Text: "the stage"}, photo, channel.Part{Type: channel.PartAudio, Ref: "note", MIME: "audio/ogg"})
	if err != nil || text != "the stage\n[Voice note] book the hotel" {
		t.Fatalf("%q, %v", text, err)
	}
	if len(files) != 1 || files[0] != (Attachment{Hash: "bytes of /media/photo", MIME: "image/png", Name: "stage.png", Size: 21}) {
		t.Fatalf("%+v", files)
	}

	if text, files, err = read(0, photo); text != "[The person sent stage.png without a message.]" || len(files) != 1 || err != nil {
		t.Fatalf("a photo alone: %q, %v, %v", text, files, err)
	}

	for name, c := range map[string]struct {
		limit int64
		part  channel.Part
		want  string
	}{
		"a file the platform lost":  {0, channel.Part{Type: channel.PartFile, Ref: "gone", Name: "rider.pdf"}, "a file (rider.pdf)"},
		"a file over the limit":     {10, photo, "an image (stage.png)"},
		"one that hides its size":   {10, channel.Part{Type: channel.PartImage, Ref: "photo"}, "an image"},
		"no speech service to hear": {0, channel.Part{Type: channel.PartAudio, Ref: "silence"}, "a voice note"},
	} {
		text, files, err := read(c.limit, c.part)
		if want := "[The person sent " + c.want + " that could not be read.]"; text != want || len(files) != 0 || err != nil {
			t.Errorf("%s: %q, %v, %v", name, text, files, err)
		}
	}
	if _, _, err := read(0, channel.Part{Type: channel.PartImage, Ref: "down"}); !channel.IsRetryable(err) {
		t.Errorf("a platform that is down is tried again later: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "channel-media-*")); len(left) != 0 {
		t.Errorf("received files left on the disk: %v", left)
	}
}

func TestAFileOfAnAnswerIsSentOrSaid(t *testing.T) {
	var mu sync.Mutex
	var got []string
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text string
			File struct {
				Name    string
				Content []byte
			}
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r.Header.Get("Idempotency-Key")+" "+in.Text+in.File.Name+" "+string(in.File.Content))
		_, _ = io.WriteString(w, `{"id":"m"}`)
	}))
	defer platform.Close()
	busy := true
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Runtime-User") != "u1" || r.URL.Query().Get("conversation") != "c1" || r.URL.Path != "/v1/files/h1":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"file_not_found","message":"no file"}}`)
		case busy:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			_, _ = io.WriteString(w, "the contract")
		}
	}))
	defer runtime.Close()

	root := t.TempDir()
	installEcho(t, root, "1.0.0")
	h := NewHost(newStore(t), channel.Catalog{Dirs: []string{root}}, fakePeople{}, NewAPI(runtime.URL, func(string) string { return "sk" }), Settings{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := h.Open(ctx, InstanceSpec{ID: "one", App: "helper", Channel: "echo@1"}, map[string]any{"api_base": platform.URL, "webhook_secret": "s"}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.CloseInstance(context.Background(), "one") }()

	in := cq.Item{ID: 7, Instance: "one", Payload: []byte(`{"chat":{"id":"+33"}}`)}
	out := h.fileReplies(in, Answer{User: "u1", Conversation: "c1", Files: []Attachment{
		{Hash: "h1", Name: "contract.pdf", Size: 12}, {Hash: "h2", Name: "lost.pdf", Size: 1}, {Hash: "h1", Name: "film.mov", Size: 1 << 40},
	}})
	if len(out) != 3 {
		t.Fatalf("%d messages for 3 files", len(out))
	}
	if err := h.deliver(ctx, &cq.Item{Instance: "one", Key: out[0].Key, Payload: out[0].Payload, Attempts: 1}); !channel.IsRetryable(err) {
		t.Fatalf("a runtime that is busy is asked again later: %v", err)
	}
	busy = false
	for _, item := range out {
		if err := h.deliver(ctx, &cq.Item{Instance: "one", Key: item.Key, Payload: item.Payload, Attempts: 1}); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"reply:7:file:0 contract.pdf the contract", "reply:7:file:1:failed Sorry, I couldn't send you the file lost.pdf. ", "reply:7:file:2:failed Sorry, I couldn't send you the file film.mov. "}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}
