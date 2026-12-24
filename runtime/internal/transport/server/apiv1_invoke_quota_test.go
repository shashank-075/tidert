package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/appmgr"
	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1_InvokeSpendsTheUsersPlanLikeAMessage(t *testing.T) {
	x := newV1Harness(t)
	x.d.appMgr = skillApps{&fakeAppMgr{apps: map[string]*appmgr.RuntimeApp{"shop": {Definition: &schema.AppDefinition{}}}}}
	id, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", id).Update("agents", `["shop"]`)
	x.call(t, "PUT", "/api/published-projects/"+id+"/plans/free", map[string]string{"X-User-ID": "user-a"}, `{"name":"Free","limits":[{"counter":"messages","amount":1,"period":"day"}]}`)
	server := map[string]string{"Authorization": "Bearer " + sk}
	rec, minted := x.do(t, "POST", "/v1/users/paul/token", server, `{}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint: %d %v", rec.Code, minted)
	}
	user := map[string]string{"Authorization": "Bearer " + minted["token"].(string)}

	rec, out := x.do(t, "POST", "/v1/agents/shop/invoke", user, `{"input":"hello"}`)
	if rec.Code == http.StatusTooManyRequests {
		t.Fatalf("the first invocation was refused: %v", out)
	}
	rec, out = x.do(t, "POST", "/v1/agents/shop/invoke", user, `{"input":"hello again"}`)
	if rec.Code != http.StatusTooManyRequests || errCodeOf(out) != "quota_reached" {
		t.Fatalf("an invocation past the plan's limit ran: %d %v", rec.Code, out)
	}
}

func TestV1_TranscriptionRefusesAnAgentTheKeyCannotReach(t *testing.T) {
	x := newV1Harness(t)
	x.d.llmClient = &llm.Client{}
	id, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", id).Update("agents", `["shop"]`)
	h := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "paul", "Content-Type": "audio/wav"}
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions?agent=someone-elses-agent", strings.NewReader("RIFF....WAVEfmt "))
	for k, v := range h {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	x.api.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "agent_not_found") {
		t.Fatalf("a transcription was attributed to an agent outside the project: %d %s", rec.Code, rec.Body.String())
	}
}

func TestV1_TranscriptionRefusesABodyThatIsNotAudio(t *testing.T) {
	x := newV1Harness(t)
	x.d.llmClient = &llm.Client{}
	_, sk, _ := x.project(t, `{"enabled":true}`)
	h := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "paul"}
	rec, out := x.do(t, "POST", "/v1/audio/transcriptions", h, `{}`)
	if rec.Code != http.StatusUnsupportedMediaType || errCodeOf(out) != "unsupported_media_type" {
		t.Fatalf("a JSON body was sent to the speech model as audio: %d %v", rec.Code, out)
	}
}
