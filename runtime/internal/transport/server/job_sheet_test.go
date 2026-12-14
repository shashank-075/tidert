package server

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/application/identity"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestJobSheet_AnswersReachTheAgentBriefing(t *testing.T) {
	h := newIdentitiesHarness(t)
	h.mux.Group(func(r chi.Router) {
		r.Use(authMiddleware)
		r.Get("/api/company-profile", h.daemon.getCompanyProfile)
		r.Patch("/api/company-profile", h.daemon.patchCompanyProfile)
	})
	if err := h.daemon.gdb.AutoMigrate(&models.CompanyProfile{}); err != nil {
		t.Fatal(err)
	}
	_, out := h.do(t, "GET", "/api/identities", "alice", nil)
	var id map[string]any
	for _, it := range identitiesOf(t, out) {
		if it["app_id"] == "chat" && it["is_default"] == true {
			id = it
		}
	}
	if id == nil {
		t.Fatal("no default identity for chat")
	}
	idPath := "/api/identities/" + id["id"].(string)

	code, out := h.do(t, "PATCH", idPath, "alice", map[string]any{
		"brief": "Always sign as the Martin bakery team.",
		"job_answers": map[string]any{
			"payment_terms": map[string]any{"label": "Payment terms", "value": "30", "text": "30 days"},
			"reminder_tone": map[string]any{"label": "Reminder tone", "value": "firm"},
		},
	})
	if code != http.StatusOK || out["brief"] != "Always sign as the Martin bakery team." {
		t.Fatalf("patch answers: %d %v", code, out)
	}
	code, out = h.do(t, "PATCH", idPath, "alice", map[string]any{"job_answers": map[string]any{"reminder_tone": nil}})
	answers, _ := out["job_answers"].(map[string]any)
	if code != http.StatusOK || answers["payment_terms"] == nil || answers["reminder_tone"] != nil {
		t.Fatalf("a patch merges answers and null removes one: %d %v", code, out)
	}
	if code, out := h.do(t, "PATCH", idPath, "bob", map[string]any{"brief": "hijack"}); code == http.StatusOK {
		t.Fatalf("another user cannot brief my agent: %d %v", code, out)
	}

	code, out = h.do(t, "PATCH", "/api/company-profile", "alice", map[string]any{
		"answers": map[string]any{"company_name": map[string]any{"label": "Company", "value": "Boulangerie Martin"}},
	})
	if code != http.StatusOK {
		t.Fatalf("company profile: %d %v", code, out)
	}
	if code, out := h.do(t, "PATCH", "/api/company-profile?scope=user:alice", "bob", map[string]any{"answers": map[string]any{}}); code == http.StatusOK {
		t.Fatalf("another user cannot write my company profile: %d %v", code, out)
	}
	code, out = h.do(t, "GET", "/api/company-profile", "alice", nil)
	company, _ := out["answers"].(map[string]any)
	if code != http.StatusOK || company["company_name"] == nil {
		t.Fatalf("company profile read back: %d %v", code, out)
	}

	store := identity.New(h.daemon.gdb)
	row, err := store.Get(t.Context(), "alice", id["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	brief := identityWorkBrief(t.Context(), store, row)
	for _, want := range []string{"Company: Boulangerie Martin", "Payment terms: 30 days", "Always sign as the Martin bakery team."} {
		if !strings.Contains(brief, want) {
			t.Fatalf("briefing misses %q:\n%s", want, brief)
		}
	}
	if strings.Contains(brief, "Reminder tone") {
		t.Fatalf("a removed answer leaves the briefing:\n%s", brief)
	}
}

func TestJobSheet_CompilesAndRejectsBrokenQuestions(t *testing.T) {
	compile := func(sheet string) []string {
		dir := t.TempDir()
		yaml := "schema_version: 1\napp:\n  app_id: sheet-demo\n  name: Sheet Demo\n  version: \"0.1.0\"\n  description: d\n  identity:\n    title: Bookkeeper\n" + sheet +
			"agents:\n  - id: main\n    role: worker\n    brain:\n      provider: anthropic\n      model: claude-sonnet-4-6\n      config:\n        api_key: \"sk-test\"\n    system_prompt: hi\n"
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := compiler.New().Compile(dir)
		if err != nil {
			t.Fatal(err)
		}
		var msgs []string
		for _, d := range res.Diagnostics.Sorted() {
			if d.Severity == diagnostic.SeverityError {
				msgs = append(msgs, d.Message)
			}
		}
		return msgs
	}
	good := "    job_sheet:\n      - id: payment_terms\n        label: Payment terms\n        type: select\n        options:\n          - { value: \"30\", label: 30 days }\n      - id: company_name\n        label: Company\n        shared: true\n    i18n:\n      fr:\n        job_sheet:\n          - id: payment_terms\n            label: Délai de paiement\n"
	if msgs := compile(good); len(msgs) != 0 {
		t.Fatalf("a valid job sheet compiles: %v", msgs)
	}
	bad := "    job_sheet:\n      - id: Pay Terms\n        label: \"\"\n        type: slider\n      - id: tone\n        label: Tone\n        type: select\n    i18n:\n      fr:\n        job_sheet:\n          - id: ghost\n            label: Fantôme\n"
	msgs := strings.Join(compile(bad), "\n")
	for _, want := range []string{"Pay Terms", "needs a label", "slider", "needs options", "ghost"} {
		if !strings.Contains(msgs, want) {
			t.Fatalf("broken job sheet must report %q, got:\n%s", want, msgs)
		}
	}
}
