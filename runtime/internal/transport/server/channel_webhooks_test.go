package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/tidert/tidert/runtime/internal/platform/config"
	"github.com/tidert/tidert/runtime/pkg/feature"
)

func channelFront(t *testing.T, opsURL string, on bool) *httptest.Server {
	t.Helper()
	if _, err := feature.Configure(map[string]bool{"channel_plugins": on}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = feature.Configure(map[string]bool{"channel_plugins": false}) })
	d := &Daemon{cfg: &config.Config{Background: config.Background{OpsURL: opsURL, OpsToken: "secret"}}, logger: slog.New(slog.DiscardHandler)}
	r := chi.NewRouter()
	d.mountChannelWebhooks(r)
	front := httptest.NewServer(r)
	t.Cleanup(front.Close)
	return front
}

func TestTheRuntimePassesAPlatformsPostToTheChannel(t *testing.T) {
	type seen struct{ method, uri, body, signature, auth, cookie string }
	got := make(chan seen, 1)
	background := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- seen{r.Method, r.URL.RequestURI(), string(body), r.Header.Get("X-Hub-Signature-256"), r.Header.Get("Authorization"), r.Header.Get("Cookie")}
		w.Header().Set("X-Channel", "yes")
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "taken")
	}))
	defer background.Close()
	front := channelFront(t, background.URL, true)

	req, _ := http.NewRequest(http.MethodPost, front.URL+"/channels/support.phone/media?ref=a%2Fb&sig=x", strings.NewReader(`{"a": 1}`))
	req.Header.Set("X-Hub-Signature-256", "sha256=abc")
	req.Header.Set("Cookie", "session=1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusAccepted || string(answer) != "taken" || resp.Header.Get("X-Channel") != "yes" {
		t.Fatalf("the platform got %d %q", resp.StatusCode, answer)
	}
	if want := (seen{"POST", "/channels/support.phone/media?ref=a%2Fb&sig=x", `{"a": 1}`, "sha256=abc", "", ""}); <-got != want {
		t.Fatalf("the channel did not get %+v", want)
	}
}

func TestOnlyTheChannelsAreReachable(t *testing.T) {
	background := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the background service got %s", r.URL)
	}))
	defer background.Close()
	front := channelFront(t, background.URL, true)
	for _, path := range []string{"/ops/jobs", "/stats", "/channels", "/channels/", "/channels/../ops/jobs", "/channels/a.b/../../ops/jobs", "/channels/%2e%2e/ops/jobs", "/channels/a.b/..%2f..%2fops/jobs", "/channels//ops/jobs"} {
		req, _ := http.NewRequest(http.MethodGet, front.URL, nil)
		req.URL.Opaque = path
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s answered %d", path, resp.StatusCode)
		}
	}
}

func TestAPlatformIsAskedToSendAgainWhileTheChannelsAreAway(t *testing.T) {
	background := httptest.NewServer(http.NotFoundHandler())
	background.Close()
	for on, want := range map[bool]int{true: http.StatusServiceUnavailable, false: http.StatusNotFound} {
		resp, err := http.Post(channelFront(t, background.URL, on).URL+"/channels/support.phone", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("channels on=%v: got %d, want %d", on, resp.StatusCode, want)
		}
	}
}
