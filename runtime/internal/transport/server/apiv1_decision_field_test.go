package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/models"
)

func TestV1_ADecisionTooLongNamesTheFieldThatWasSent(t *testing.T) {
	x := newV1Harness(t)
	_, bus, _, paths, cleanup := setupBridge(t)
	defer cleanup()
	x.d.sessionStore = bus
	x.d.sessionPaths = paths

	projID, sk, _ := x.project(t, `{"enabled":true}`)
	x.d.gdb.Model(&models.PublicProject{}).Where("id = ?", projID).Update("agents", `["shop"]`)
	a := map[string]string{"Authorization": "Bearer " + sk, v1UserHeader: "claire"}
	x.do(t, "PUT", "/v1/users/claire", map[string]string{"Authorization": "Bearer " + sk}, `{}`)
	var u models.PublicEndUser
	x.d.gdb.First(&u, "project_id = ? AND external_id = ?", projID, "claire")
	_, _ = bus.AppendDurable(context.Background(), sessionstore.Event{Type: sessionstore.EventSessionStarted, SessionID: "conv-dec", AppID: "shop", UserID: embedUserPrefix + u.ID})

	long := strings.Repeat("x", 100_001)
	short := strings.Repeat("x", 1001)
	for body, field := range map[string]string{
		`{"output":"` + long + `"}`:                    "output",
		`{"answer":"` + long + `"}`:                    "answer",
		`{"error":"` + short + `"}`:                    "error",
		`{"decision":"deny","reason":"` + short + `"}`: "reason",
	} {
		rec, out := x.do(t, "POST", "/v1/conversations/conv-dec/approvals/ap-1", a, body)
		if got := fieldsOf(out); rec.Code != http.StatusUnprocessableEntity || got[field] == nil {
			t.Errorf("%s too long: %d %v, want fields.%s", field, rec.Code, got, field)
		}
	}
}
