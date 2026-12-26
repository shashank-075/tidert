package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/channel"
)

func TestConnectingANumberWithMetasWindow(t *testing.T) {
	t.Parallel()
	const (
		exchange  = "GET /v27.0/oauth/access_token"
		numbers   = "GET /v27.0/77/phone_numbers"
		subscribe = "POST /v27.0/77/subscribed_apps"
		register  = "POST /v27.0/1001/register"
		state     = "GET /v27.0/1001"
	)
	for name, c := range map[string]struct {
		answer     string
		numbers    string
		platform   string
		noRegister bool
		calls      []string
		refused    string
		pin        bool
	}{
		"a new number":                {answer: `{"code":"c","waba_id":"77","phone_number_id":"1001"}`, calls: []string{exchange, subscribe, register}, pin: true},
		"a number kept in the app":    {answer: `{"code":"c","waba_id":"77","in_app":true}`, numbers: `[{"id":"1001"}]`, calls: []string{exchange, numbers, subscribe}},
		"a number registered before":  {answer: `{"code":"c","waba_id":"77","phone_number_id":"1001"}`, noRegister: true, platform: "CLOUD_API", calls: []string{exchange, subscribe, register, state}},
		"a number that cannot be":     {answer: `{"code":"c","waba_id":"77","phone_number_id":"1001"}`, noRegister: true, platform: "ON_PREMISE", calls: []string{exchange, subscribe, register, state}, refused: "no register"},
		"several and none was chosen": {answer: `{"code":"c","waba_id":"77"}`, numbers: `[{"id":"1001"},{"id":"1002"}]`, calls: []string{exchange, numbers}, refused: "2 numbers"},
		"an id that is a path":        {answer: `{"code":"c","waba_id":"77/x"}`, refused: "start again"},
		"no code":                     {answer: `{"waba_id":"77"}`, refused: "start again"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls []string
			var pin string
			meta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				at := r.Method + " " + r.URL.Path
				calls = append(calls, at)
				if want := map[bool]string{true: "", false: "Bearer business"}[at == exchange]; r.Header.Get("Authorization") != want {
					t.Errorf("%s with %q", at, r.Header.Get("Authorization"))
				}
				switch at {
				case exchange:
					if q := r.URL.Query(); q.Get("client_id") != "app-1" || q.Get("client_secret") != "sec" || q.Get("code") != "c" {
						t.Errorf("exchanged with %v", q)
					}
					_, _ = io.WriteString(w, `{"access_token":"business"}`)
				case numbers:
					list := c.numbers
					if list == "" {
						list = "[]"
					}
					_, _ = io.WriteString(w, `{"data":`+list+`}`)
				case register:
					var in map[string]string
					_ = json.NewDecoder(r.Body).Decode(&in)
					pin = in["pin"]
					if c.noRegister {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = io.WriteString(w, `{"error":{"code":133005,"message":"no register"}}`)
						return
					}
					_, _ = io.WriteString(w, `{"success":true}`)
				case state:
					_, _ = io.WriteString(w, `{"platform_type":"`+c.platform+`"}`)
				default:
					_, _ = io.WriteString(w, `{"success":true}`)
				}
			}))
			defer meta.Close()
			got, err := (&plugin{}).Connect(t.Context(), channel.ConnectParams{
				Config:  map[string]any{"app_id": "app-1", "signup_config_id": "cfg", "api_base": meta.URL},
				Secrets: map[string]string{"app_secret": "sec"}, Answer: json.RawMessage(c.answer)})
			if !reflect.DeepEqual(calls, c.calls) {
				t.Errorf("called %v, want %v", calls, c.calls)
			}
			if c.refused != "" {
				if err == nil || channel.IsRetryable(err) || !strings.Contains(err.Error(), c.refused) {
					t.Fatalf("refused with %v", err)
				}
				return
			}
			want := map[string]any{"phone_number_id": "1001", "access_token": "business"}
			if c.pin {
				want["pin"] = pin
				if len(pin) != 6 {
					t.Errorf("the pin %q", pin)
				}
			}
			if err != nil || !reflect.DeepEqual(got.Settings, want) {
				t.Fatalf("got %v, %v", got.Settings, err)
			}
		})
	}
}

func TestTheConnectPageNeedsMetasApp(t *testing.T) {
	t.Parallel()
	config := map[string]any{"app_id": "app-1", "signup_config_id": "</script>"}
	got, err := (&plugin{}).Connect(t.Context(), channel.ConnectParams{Config: config})
	if err != nil || got.Page == nil || strings.Contains(got.Page.Script, "</script>") || !strings.Contains(got.Page.Script, `"app":"app-1"`) {
		t.Fatalf("%+v, %v", got.Page, err)
	}
	delete(config, "app_id")
	if _, err := (&plugin{}).Connect(t.Context(), channel.ConnectParams{Config: config}); err == nil || !strings.Contains(err.Error(), "app_id") {
		t.Fatalf("without an app: %v", err)
	}
}
