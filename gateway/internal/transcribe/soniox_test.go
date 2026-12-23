package transcribe

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tidert/tidert/gateway/internal/credentials"
)

// fakeSoniox answers as Soniox's file API and keeps every call it received.
type fakeSoniox struct {
	mu     sync.Mutex
	calls  []string
	asked  map[string]any
	polls  int
	fail   map[string]int
	broken bool
}

func (f *fakeSoniox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := r.Method + " " + r.URL.Path
	f.calls = append(f.calls, call)
	if r.Header.Get("Authorization") != "Bearer key-1" {
		http.Error(w, "no key", http.StatusUnauthorized)
		return
	}
	if status := f.fail[call]; status != 0 {
		http.Error(w, `{"message":"refused"}`, status)
		return
	}
	answer := func(status int, body string) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	switch call {
	case "POST /v1/files":
		file, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		audio, _ := io.ReadAll(file)
		if string(audio) != "OggS-voice" {
			http.Error(w, "wrong audio", http.StatusBadRequest)
			return
		}
		answer(http.StatusCreated, `{"id":"file-1"}`)
	case "POST /v1/transcriptions":
		_ = json.NewDecoder(r.Body).Decode(&f.asked)
		answer(http.StatusCreated, `{"id":"job-1","status":"queued","audio_duration_ms":null}`)
	case "GET /v1/transcriptions/job-1":
		f.polls++
		switch {
		case f.broken:
			answer(http.StatusOK, `{"id":"job-1","status":"error","error_type":"invalid_audio","error_message":"not audio"}`)
		case f.polls < 2:
			answer(http.StatusOK, `{"id":"job-1","status":"processing"}`)
		default:
			answer(http.StatusOK, `{"id":"job-1","status":"completed","audio_duration_ms":4250}`)
		}
	case "GET /v1/transcriptions/job-1/transcript":
		answer(http.StatusOK, `{"id":"job-1","text":" Bonjour Nova. On joue quand ?","tokens":[
			{"text":"Bonjour","start_ms":100,"end_ms":600},{"text":" Nova","start_ms":600,"end_ms":900},{"text":".","start_ms":900,"end_ms":950},
			{"text":" On joue quand","start_ms":1500,"end_ms":2600},{"text":" ?","start_ms":2600,"end_ms":2700}]}`)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakeSoniox) deleted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, http.MethodDelete) {
			out = append(out, c)
		}
	}
	return out
}

func startSoniox(t *testing.T, f *fakeSoniox) *credentials.Resolved {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &credentials.Resolved{Compat: SonioxDialect, APIKey: "key-1", BaseURL: srv.URL}
}

func waitDeleted(t *testing.T, f *fakeSoniox, want string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if strings.Join(f.deleted(), ", ") == want {
			return
		}
	}
	t.Fatalf("deleted at the provider: %v, want %s", f.deleted(), want)
}

var voice = SonioxRequest{Audio: []byte("OggS-voice"), Filename: "voice.ogg", Model: "stt-async-v5", Languages: []string{"fr", "en"}, Prompt: "A tour call", Terms: []string{"Nova Reyes"}}

func TestSonioxTranscribesAndLeavesNothingBehind(t *testing.T) {
	f := &fakeSoniox{}
	body, status, err := Soniox(context.Background(), nil, startSoniox(t, f), voice)
	if err != nil || status != http.StatusOK {
		t.Fatalf("status %d, error %v", status, err)
	}
	var got struct {
		Text     string
		Duration float64
		Segments []struct {
			Start, End float64
			Text       string
		}
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Text != "Bonjour Nova. On joue quand ?" || got.Duration != 4.25 {
		t.Fatalf("got %+v", got)
	}
	if len(got.Segments) != 2 || got.Segments[1].Start != 1.5 || got.Segments[1].End != 2.7 {
		t.Fatalf("segments: %+v", got.Segments)
	}
	asked, _ := json.Marshal(f.asked)
	if want := `{"context":{"terms":["Nova Reyes"],"text":"A tour call"},"file_id":"file-1","language_hints":["fr","en"],"model":"stt-async-v5"}`; string(asked) != want {
		t.Fatalf("asked %s", asked)
	}
	waitDeleted(t, f, "DELETE /v1/transcriptions/job-1, DELETE /v1/files/file-1")
}

func TestSonioxFailures(t *testing.T) {
	for name, c := range map[string]struct {
		fake   *fakeSoniox
		status int
		left   string
	}{
		"a refused key is the gateway's problem": {&fakeSoniox{fail: map[string]int{"POST /v1/files": 401}}, http.StatusBadGateway, ""},
		"no credit left":                         {&fakeSoniox{fail: map[string]int{"POST /v1/transcriptions": 402}}, http.StatusBadGateway, "DELETE /v1/files/file-1"},
		"too many at once":                       {&fakeSoniox{fail: map[string]int{"POST /v1/transcriptions": 429}}, http.StatusTooManyRequests, "DELETE /v1/files/file-1"},
		"a file that is not audio":               {&fakeSoniox{broken: true}, http.StatusUnprocessableEntity, "DELETE /v1/transcriptions/job-1, DELETE /v1/files/file-1"},
	} {
		t.Run(name, func(t *testing.T) {
			_, status, err := Soniox(context.Background(), nil, startSoniox(t, c.fake), voice)
			if err == nil || status != c.status {
				t.Fatalf("status %d, error %v, want %d", status, err, c.status)
			}
			if strings.Contains(err.Error(), "key-1") {
				t.Fatalf("the error holds the key: %v", err)
			}
			waitDeleted(t, c.fake, c.left)
		})
	}
}

func TestSonioxStopsWithTheCaller(t *testing.T) {
	f := &fakeSoniox{polls: -1 << 30}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, status, err := Soniox(ctx, nil, startSoniox(t, f), voice); err == nil || status != http.StatusGatewayTimeout {
		t.Fatalf("status %d, error %v", status, err)
	}
	waitDeleted(t, f, "DELETE /v1/transcriptions/job-1, DELETE /v1/files/file-1")
}

func TestHintsFitOpenAI(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("--b\r\nContent-Disposition: form-data; name=\"language\"\r\n\r\nfr, en\r\n--b\r\nContent-Disposition: form-data; name=\"terms\"\r\n\r\nNova Reyes\r\n--b\r\nContent-Disposition: form-data; name=\"terms\"\r\n\r\nOmar S\r\n--b--\r\n"))
	r.Header.Set("Content-Type", "multipart/form-data; boundary=b")
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		t.Fatal(err)
	}
	languages, terms := Hints(r)
	if strings.Join(languages, "|") != "fr|en" || strings.Join(terms, "|") != "Nova Reyes|Omar S" {
		t.Fatalf("languages %q, terms %q", languages, terms)
	}
	if language, prompt := OpenAIHints(languages, terms, "A call"); language != "" || prompt != "A call\nNova Reyes, Omar S" {
		t.Fatalf("language %q, prompt %q", language, prompt)
	}
	if language, prompt := OpenAIHints([]string{"fr"}, nil, "A call"); language != "fr" || prompt != "A call" {
		t.Fatalf("one language and a prompt must reach OpenAI unchanged: %q %q", language, prompt)
	}
}
