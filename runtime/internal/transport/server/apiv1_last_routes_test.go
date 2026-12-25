package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

type sttEcho struct{ llm.Service }

func (sttEcho) Transcribe(_ context.Context, req *llm.TranscribeRequest, sink llm.AudioSink) error {
	if err := sink.Send(llm.FinalFrame("bonjour")); err != nil {
		return err
	}
	return sink.Send(llm.DoneFrame())
}

func TestV1_SpeechComesBackAsText(t *testing.T) {
	x := newV1Harness(t)
	client, err := llm.NewClient(llm.ClientConfig{Local: sttEcho{}})
	if err != nil {
		t.Fatal(err)
	}
	x.d.llmClient = client
	_, sk, _ := x.project(t, `{"enabled":true}`)
	x.do(t, "PUT", "/v1/users/paul", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions?language=fr", strings.NewReader("RIFF....WAVEfmt "))
	req.Header.Set("Authorization", "Bearer "+sk)
	req.Header.Set(v1UserHeader, "paul")
	req.Header.Set("Content-Type", "audio/wav")
	rec := httptest.NewRecorder()
	x.api.ServeHTTP(rec, req)
	v1RecordSample(t, "POST", "/v1/audio/transcriptions?language=fr", rec.Code, rec.Header().Get("Content-Type"), nil, rec.Body.Bytes())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"text":"bonjour"`) || !strings.Contains(rec.Body.String(), `"language":"fr"`) {
		t.Fatalf("transcription: %d %s", rec.Code, rec.Body.String())
	}
}

func TestV1_EveryConversationOfAUserStreams(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths
	_, sk, _ := x.project(t, `{"enabled":true}`)
	x.do(t, "PUT", "/v1/users/paul", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/v1/events", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+sk)
	req.Header.Set(v1UserHeader, "paul")
	rec := httptest.NewRecorder()
	x.api.ServeHTTP(rec, req)
	v1RecordSample(t, "GET", "/v1/events", rec.Code, rec.Header().Get("Content-Type"), nil, rec.Body.Bytes())
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("events: %d %q %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

func TestV1_AConversationFileGetsADownloadLink(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths
	x.d.appMgr = skillApps{&fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"shop": {Definition: &schema.AppDefinition{}}}}}
	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	_, minted := x.do(t, "POST", "/v1/users/claire/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "claire")
	wd := t.TempDir()
	if err := os.WriteFile(filepath.Join(wd, "report.pdf"), []byte("%PDF-1.7"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: "conv-file-link", AppID: "shop", UserID: embedUserPrefix + u.ID, Meta: &sessionstore.MetaPayload{Workdir: wd}}); err != nil {
		t.Fatal(err)
	}
	rec, out := x.do(t, "POST", "/v1/conversations/conv-file-link/files/link", auth, `{"path":"report.pdf"}`)
	if rec.Code != http.StatusOK || out["path"] != "report.pdf" || !strings.Contains(out["url"].(string), "/workspace/download/report.pdf?") {
		t.Fatalf("link: %d %v", rec.Code, out)
	}
}

func TestV1_AScreenFunctionAnswersItsOutput(t *testing.T) {
	if _, err := exec.LookPath("bun"); err != nil {
		if home, herr := os.UserHomeDir(); herr != nil || func() bool { _, serr := os.Stat(filepath.Join(home, ".bun", "bin", "bun")); return serr != nil }() {
			t.Skip("screen functions run on Bun, which is not installed here")
		}
	}
	x := newV1Harness(t)
	bundle := t.TempDir()
	if err := os.MkdirAll(filepath.Join(bundle, "functions"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := `export default defineTool({ description: "Opening hours.", screen: true, agent: false, async run({ day }) { return { day, open: "09:00" }; } });`
	if err := os.WriteFile(filepath.Join(bundle, "functions", "hours.ts"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	x.d.functions = newAppFunctions()
	x.d.appMgr = skillApps{&fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"shop": {Meta: &appmgr.App{AppID: "shop", Enabled: true}, BundleDir: bundle, Definition: &schema.AppDefinition{}}}}}
	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	_, minted := x.do(t, "POST", "/v1/users/claire/token", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	auth := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}
	rec, out := x.do(t, "POST", "/v1/agents/shop/functions/hours", auth, `{"day":"friday"}`)
	output, _ := out["output"].(map[string]any)
	if rec.Code != http.StatusOK || output["day"] != "friday" || output["open"] != "09:00" {
		t.Fatalf("screen function: %d %v", rec.Code, out)
	}
}
