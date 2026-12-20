package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

func TestWorkspaceDownload_AShortSignedLinkStreamsOneFileAsAnAttachment(t *testing.T) {
	_, bus, _, _, cleanup := setupBridge(t)
	defer cleanup()
	d := signingTestDaemon()
	d.sessionStore = bus
	d.logger = slog.New(slog.NewTextHandler(io.Discard, nil))

	const app, session = "tide-craft", "dl-sess"
	wd := t.TempDir()
	if _, err := bus.AppendDurable(context.Background(), sessionstore.Event{
		Type: sessionstore.EventSessionStarted, SessionID: session, AppID: app, UserID: "u",
		Meta: &sessionstore.MetaPayload{Workdir: wd},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wd, "Projets/Café"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd, "Projets/Café/Devis final.pdf"), []byte("%PDF-body"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd, "Secret.md"), []byte("no"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200 && d.sessionFolder(session) == ""; i++ {
		time.Sleep(5 * time.Millisecond)
	}

	r := chi.NewRouter()
	r.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/download/*", d.serveWorkspaceDownload)
	get := func(u string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, u, nil))
		return w
	}

	link := d.downloadLink(app, session, "Projets/Café/Devis final.pdf", time.Now())
	w := get(link)
	if w.Code != http.StatusOK || w.Body.String() != "%PDF-body" {
		t.Fatalf("the link serves the file: %d %s", w.Code, w.Body.String())
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Fatalf("the file is saved, not shown: %q", cd)
	}

	other := strings.Replace(link, "Projets/Caf%C3%A9/Devis%20final.pdf", "Secret.md", 1)
	if other == link || get(other).Code != http.StatusForbidden {
		t.Fatal("a link opens only the file it was signed for")
	}
	if get(strings.Replace(link, session, "other-sess", 1)).Code != http.StatusForbidden {
		t.Fatal("a link opens only the session it was signed for")
	}
	if get(d.downloadLink(app, session, "Projets/Café/Devis final.pdf", time.Now().Add(-10*time.Minute))).Code != http.StatusForbidden {
		t.Fatal("an expired link is refused")
	}
	if get(strings.SplitN(link, "?", 2)[0]).Code != http.StatusForbidden {
		t.Fatal("no signature, no file")
	}
}

func TestWorkspaceDownload_OnlyTheOwnerGetsALink(t *testing.T) {
	h := newAPIHarness(t)
	h.mux.With(authMiddleware).Get("/api/apps/{app_id}/sessions/{session_id}/workspace/files/*", h.daemon.getWorkspaceFile)
	h.mux.Get("/api/apps/{app_id}/sessions/{session_id}/workspace/download/*", h.daemon.serveWorkspaceDownload)

	code, body := h.do(t, "POST", "/api/apps/app-1/sessions", "user-A", `{"title":"t","workdir":`+jsonQuote(ownWorkdir(t, "app-1", "user-A"))+`}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, string(body))
	}
	var created map[string]any
	decodeBody(t, body, &created)
	sid := created["session_id"].(string)
	mustWrite(t, filepath.Join(created["workdir"].(string), "Rapport.pdf"), "%PDF")

	base := "/api/apps/app-1/sessions/" + sid + "/workspace/files/Rapport.pdf?link=1"
	if code, _ := h.do(t, "GET", base, "user-B", ""); code == http.StatusOK {
		t.Fatal("another user never gets a link")
	}
	code, body = h.do(t, "GET", base, "user-A", "")
	if code != http.StatusOK {
		t.Fatalf("owner link: %d %s", code, string(body))
	}
	var link struct {
		URL string `json:"url"`
	}
	decodeBody(t, body, &link)
	if code, body = h.do(t, "GET", link.URL, "", ""); code != http.StatusOK || string(body) != "%PDF" {
		t.Fatalf("the link opens without a session token: %d %s", code, string(body))
	}
}
