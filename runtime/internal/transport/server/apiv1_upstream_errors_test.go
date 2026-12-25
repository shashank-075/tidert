package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestV1Fail_AnUpstreamFailureKeepsItsCodeAndAnInternalOneSaysNothing(t *testing.T) {
	send := func(p v1Problem) (int, map[string]any) {
		rec := httptest.NewRecorder()
		v1Fail(rec, httptest.NewRequest("GET", "/v1/x", nil), p)
		var out struct {
			Error map[string]any `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.Error
	}
	cases := []struct {
		in        v1Problem
		code      string
		retryable bool
	}{
		{v1Problem{Status: http.StatusGatewayTimeout, Code: "timeout", Message: "The agent did not finish within the timeout."}, "timeout", true},
		{v1Problem{Status: http.StatusBadGateway, Code: "authorize_failed", Message: "The sign-in could not be started with the service. Retry later."}, "authorize_failed", true},
		{v1Problem{Status: http.StatusBadGateway}, "internal_error", true},
		{v1Problem{Status: http.StatusInternalServerError, Code: "db_locked", Message: "sqlite: database is locked"}, "internal_error", true},
		{v1Problem{Status: http.StatusServiceUnavailable, Code: "oauth_unavailable", Message: "off"}, "oauth_unavailable", true},
	}
	for _, c := range cases {
		status, body := send(c.in)
		if status != c.in.Status || body["code"] != c.code || body["retryable"] != c.retryable {
			t.Errorf("%d %q: got %d %v, want code %q retryable %v", c.in.Status, c.in.Code, status, body, c.code, c.retryable)
		}
		if c.code == "internal_error" && body["message"] == c.in.Message && c.in.Message != "" {
			t.Errorf("an internal error never shows its own message: %v", body)
		}
	}
}
