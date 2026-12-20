package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/tidert/tidert/runtime/internal/application/blobstore"
)

func TestAPIv1_AFileUploadedOnceTravelsWithAMessage(t *testing.T) {
	d := &Daemon{blobStore: blobstore.New(t.TempDir())}

	req := httptest.NewRequest(http.MethodPost, "/v1/files?name=rider%2Fv2.pdf", strings.NewReader("%PDF-1.7 rider"))
	req.Header.Set("Content-Type", "application/pdf; charset=binary")
	rec := httptest.NewRecorder()
	d.v1UploadFile(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	var file v1Attachment
	if err := json.Unmarshal(rec.Body.Bytes(), &file); err != nil {
		t.Fatal(err)
	}
	if !isHexHash(file.Hash) || file.Mime != "application/pdf" || file.Size != 14 || file.Name != "riderv2.pdf" {
		t.Fatalf("upload answered %+v", file)
	}

	ok := httptest.NewRecorder()
	refs, accepted := d.v1Attachments(ok, httptest.NewRequest(http.MethodPost, "/", nil), []v1Attachment{{Hash: file.Hash, Mime: "application/pdf", Size: 999, Name: "rider.pdf"}})
	if !accepted || len(refs) != 1 || refs[0].Size != 14 || refs[0].Name != "rider.pdf" {
		t.Fatalf("attachments = %+v (accepted %v): the size must come from the stored file", refs, accepted)
	}

	unknown := httptest.NewRecorder()
	if _, accepted := d.v1Attachments(unknown, httptest.NewRequest(http.MethodPost, "/", nil), []v1Attachment{{Hash: strings.Repeat("ab", 32)}}); accepted || unknown.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a hash never uploaded was accepted (%d)", unknown.Code)
	}
	tooMany := make([]v1Attachment, v1MaxAttachments+1)
	if _, accepted := d.v1Attachments(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), tooMany); accepted {
		t.Fatal("more than 10 files were accepted")
	}
}

func TestAPIv1_AFileIsUsableOnlyByWhoUploadedIt(t *testing.T) {
	d := &Daemon{blobStore: blobstore.New(t.TempDir())}
	as := func(p *v1Principal, method, target, body string) *http.Request {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		return req.WithContext(context.WithValue(req.Context(), v1PrincipalKey, p))
	}
	alice := &v1Principal{Kind: v1Account, Account: "alice"}
	bob := &v1Principal{Kind: v1Account, Account: "bob"}

	up := httptest.NewRecorder()
	req := as(alice, http.MethodPost, "/v1/files?name=contract.pdf", "%PDF-1.7 alice's contract")
	req.Header.Set("Content-Type", "application/pdf")
	d.v1UploadFile(up, req)
	if up.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", up.Code, up.Body.String())
	}
	var file v1Attachment
	_ = json.Unmarshal(up.Body.Bytes(), &file)

	if _, ok := d.v1Attachments(httptest.NewRecorder(), as(alice, http.MethodPost, "/", ""), []v1Attachment{{Hash: file.Hash}}); !ok {
		t.Fatal("the uploader could not attach their own file")
	}
	refused := httptest.NewRecorder()
	if _, ok := d.v1Attachments(refused, as(bob, http.MethodPost, "/", ""), []v1Attachment{{Hash: file.Hash}}); ok || refused.Code != http.StatusUnprocessableEntity {
		t.Fatalf("another caller attached a file it never uploaded (%d)", refused.Code)
	}

	kb := httptest.NewRecorder()
	kreq := as(bob, http.MethodPost, "/v1/knowledge/kb1/documents", `{"file_hash":"`+file.Hash+`","name":"x.pdf"}`)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("kb", "kb1")
	kreq = kreq.WithContext(context.WithValue(kreq.Context(), chi.RouteCtxKey, rctx))
	d.v1AddKnowledgeDocument(kb, kreq)
	if kb.Code == http.StatusCreated || !strings.Contains(kb.Body.String(), "file_hash") {
		t.Fatalf("another caller indexed a file it never uploaded: %d %s", kb.Code, kb.Body.String())
	}
}
