package commands

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidert/tidert/clients/cli/internal/client"
)

// runSecretSet runs `tide secret set my-app API_KEY` with stdin, against a
// fake daemon, and returns the value the daemon received.
func runSecretSet(t *testing.T, stdin string) (string, error) {
	t.Helper()
	var got string
	rt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/api/apps/my-app/secrets/API_KEY" {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			got = body["value"]
		}
		w.WriteHeader(http.StatusOK)
		if r.URL.Path == "/health" {
			_, _ = w.Write([]byte(`{"status":"ok","service":"tided"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer rt.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(client.EnvDaemonURL, rt.URL)
	t.Setenv(client.CredentialsEnv, "")

	cmd := NewSecret()
	cmd.SetArgs([]string{"set", "my-app", "API_KEY"})
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	return got, err
}

func TestSecretSet_ReadsAWholePipedValue(t *testing.T) {
	long := strings.Repeat("k", 10000) // over the 4096 bytes one Read returned
	got, err := runSecretSet(t, long+"\n")
	if err != nil {
		t.Fatalf("secret set: %v", err)
	}
	if got != long {
		t.Fatalf("daemon got %d bytes, want %d", len(got), len(long))
	}
}

func TestSecretSet_RefusesAnEmptyValue(t *testing.T) {
	got, err := runSecretSet(t, "  \n")
	if err == nil || !strings.Contains(err.Error(), "empty value") {
		t.Fatalf("err = %v, want an empty value error", err)
	}
	if got != "" {
		t.Fatalf("an empty value reached the daemon")
	}
}

func TestReadSecretValue_RefusesAnOversizedValue(t *testing.T) {
	_, err := readSecretValue(strings.NewReader(strings.Repeat("x", maxSecretBytes+1)), &bytes.Buffer{}, "K")
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want too large", err)
	}
}
