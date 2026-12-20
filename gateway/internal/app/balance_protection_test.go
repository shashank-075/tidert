package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/tidert/tidert/gateway/internal/auth"
	"github.com/tidert/tidert/gateway/internal/config"
	"github.com/tidert/tidert/gateway/internal/credentials"
	"github.com/tidert/tidert/gateway/internal/db"
	"github.com/tidert/tidert/gateway/internal/modal"
	modalcfg "github.com/tidert/tidert/gateway/internal/modal/config"
	modalserver "github.com/tidert/tidert/gateway/internal/modal/server"
	"github.com/tidert/tidert/gateway/internal/models"
	"github.com/tidert/tidert/gateway/internal/quota"
	"github.com/tidert/tidert/gateway/internal/usage"
)

// spend adds up what a fake provider charges, whatever the caller does next.
type spend struct {
	mu    sync.Mutex
	usd   float64
	calls int
}

func (s *spend) add(usd float64) {
	s.mu.Lock()
	s.usd += usd
	s.calls++
	s.mu.Unlock()
}

func (s *spend) total() (float64, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.usd, s.calls
}

// answersToTheLimit is the worst a provider can do: it fills the whole answer.
func answersToTheLimit(s *spend) func(http.ResponseWriter, map[string]any) {
	return func(w http.ResponseWriter, body map[string]any) {
		limit, _ := body["max_tokens"].(float64)
		if v, ok := body["max_completion_tokens"].(float64); ok {
			limit = v
		}
		if limit == 0 {
			limit = 128_000
		}
		time.Sleep(50 * time.Millisecond)
		s.add(10*0.0025/1000 + limit*0.01/1000)
		jsonReplyUsage("ok", 10, int(limit))(w, body)
	}
}

func together(n int, call func(i int)) {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); call(i) }()
	}
	wg.Wait()
}

const balance = 0.10

func TestBalances_NoBurstSpendsMoreThanTheBalanceThatPays(t *testing.T) {
	id := newIssuer(t)
	up := newUpstream(t)
	g := newGateway(t, func(c *config.Config) {
		id.trust(c)
		c.APIKeysEnabled = true
	})
	g.routeAs(up, "m1", "up-model", id.token(t, "admin-1", "roles", []string{"admin"}))
	plan := func(name string, def map[string]any) {
		g.admin("POST", "/admin/quota/plans", map[string]any{"id": name, "name": name, "quota_def": def})
	}
	plan("payg", map[string]any{"prepaid_only": true})
	plan("one", map[string]any{"requests": map[string]any{"per_day": map[string]any{"limit": 1}}})

	payers := map[string]func(t *testing.T) []string{
		"prepaid account": func(t *testing.T) []string {
			g.admin("PUT", "/admin/quota/users/ana", map[string]any{"plan_id": "payg"})
			g.admin("POST", "/admin/quota/users/ana/wallet", map[string]any{"amount_usd": balance})
			return bearer(id.token(t, "ana"))
		},
		"wallet after a spent plan": func(t *testing.T) []string {
			g.admin("PUT", "/admin/quota/users/ben", map[string]any{"plan_id": "one"})
			up.reply = jsonReplyUsage("ok", 1, 1)
			who := bearer(id.token(t, "ben"))
			if code, out := g.do("POST", "/v1/chat/completions", chatOf("q"), who...); code != 200 {
				t.Fatalf("the plan's one request: %d %s", code, out)
			}
			g.admin("POST", "/admin/quota/users/ben/wallet", map[string]any{"amount_usd": balance})
			return who
		},
		"published project": func(t *testing.T) []string {
			who := bearer(id.token(t, "cleo"))
			if code, out := g.do("PUT", "/v1/projects/0b9e3b1c-5a53-4f7e-9d55-3f2f6f1f0a11/account", map[string]any{"name": "cafe"}, who...); code/100 != 2 {
				t.Fatalf("open: %d %s", code, out)
			}
			g.admin("POST", "/admin/quota/users/proj_0b9e3b1c-5a53-4f7e-9d55-3f2f6f1f0a11/wallet", map[string]any{"amount_usd": balance})
			if code, out := g.do("PUT", "/v1/projects/0b9e3b1c-5a53-4f7e-9d55-3f2f6f1f0a11/mode", map[string]any{"mode": "live"}, who...); code != 200 {
				t.Fatalf("go live: %d %s", code, out)
			}
			code, out := g.do("POST", "/v1/projects/0b9e3b1c-5a53-4f7e-9d55-3f2f6f1f0a11/keys", nil, who...)
			var k struct{ Token string }
			if _ = json.Unmarshal(out, &k); k.Token == "" {
				t.Fatalf("key: %d", code)
			}
			return bearer(k.Token)
		},
	}
	for name, open := range payers {
		t.Run(name, func(t *testing.T) {
			burst(t, g, up, open(t))
		})
	}
}

// burst sends many requests at once to a provider that fills every answer, and
// checks that it never charges more than the balance.
func burst(t *testing.T, g *gateway, up *upstream, who []string) {
	t.Helper()
	provider := &spend{}
	up.mu.Lock()
	up.reply = answersToTheLimit(provider)
	up.mu.Unlock()
	var mu sync.Mutex
	seen := map[int]int{}
	together(40, func(int) {
		code, _ := g.do("POST", "/v1/chat/completions", chatOf("q"), who...)
		mu.Lock()
		seen[code]++
		mu.Unlock()
	})
	spent, calls := provider.total()
	t.Logf("answers %v, %d provider calls, $%.4f of $%.2f", seen, calls, spent, balance)
	if calls == 0 || seen[200] == 0 {
		t.Fatal("a funded balance serves")
	}
	if spent > balance+1e-9 {
		t.Fatalf("the provider charged $%.4f to a $%.2f balance", spent, balance)
	}
}

type fakeMedia struct{ spend }

func (f *fakeMedia) Generate(_ context.Context, _, _ string, req modal.ImageGenerateRequest) (*modal.ImageGenerateResponse, error) {
	time.Sleep(100 * time.Millisecond)
	n := max(req.N, 1)
	f.add(0.04 * float64(n))
	return &modal.ImageGenerateResponse{Images: make([]modal.GeneratedImage, n)}, nil
}

func (f *fakeMedia) Speech(_ context.Context, _, _ string, req modal.AudioSpeechRequest) (*modal.AudioSpeechResponse, error) {
	f.add(0.015 * float64(len(req.Input)) / 1000)
	return &modal.AudioSpeechResponse{ContentType: "audio/mpeg", Stream: io.NopCloser(bytes.NewReader(make([]byte, 8<<20)))}, nil
}

type fakeVideo struct{ spend }

func (f *fakeVideo) Generate(_ context.Context, _, _ string, req modal.VideoGenerateRequest) (*modal.VideoGenerateResponse, error) {
	time.Sleep(100 * time.Millisecond)
	f.add(float64(req.Duration) * 0.6 / 60)
	return &modal.VideoGenerateResponse{DurationS: float64(req.Duration)}, nil
}

type fakeRealtime struct{ spend }

func (f *fakeRealtime) Open(context.Context, string, string, modal.RealtimeOpenOptions) (modal.RealtimeSession, error) {
	return &talkative{f: f, ask: make(chan struct{}, 64)}, nil
}

type talkative struct {
	f   *fakeRealtime
	ask chan struct{}
}

func (s *talkative) Read(ctx context.Context) (modal.RealtimeFrame, error) {
	select {
	case <-s.ask:
		s.f.add(8000*0.001/1000 + 4096*0.005/1000)
		return modal.RealtimeFrame{IsText: true, Data: []byte(`{"type":"response.done","response":{"usage":{"total_tokens":12096,"input_tokens":8000,"output_tokens":4096}}}`)}, nil
	case <-ctx.Done():
		return modal.RealtimeFrame{}, ctx.Err()
	}
}
func (s *talkative) Write(context.Context, modal.RealtimeFrame) error {
	s.ask <- struct{}{}
	return nil
}
func (s *talkative) Close(string) error { return nil }

func TestBalances_MediaIsPaidByTheWalletAndNeverPastIt(t *testing.T) {
	id := newIssuer(t)
	var cfg config.Config
	g := newGateway(t, func(c *config.Config) { id.trust(c); cfg = *c })
	g.adminAuth = bearer(id.token(t, "admin-1", "roles", []string{"admin"}))
	g.admin("POST", "/admin/quota/plans", map[string]any{"id": "payg", "name": "payg", "quota_def": map[string]any{"prepaid_only": true}})
	g.admin("POST", "/admin/providers", map[string]any{"slug": "fakemedia", "name": "Fake", "compat": "fakemedia", "auth_type": "api_key"})
	g.admin("POST", "/admin/credentials", map[string]any{"provider_slug": "fakemedia", "label": "x", "raw_value": "sk-fake"})
	for alias, m := range map[string]map[string]any{
		"img":   {"kind": "image", "cost_per_image": 0.04},
		"voice": {"kind": "audio", "cost_per_1k_input_tokens": 0.015},
		"clip":  {"kind": "video", "cost_per_minute_audio": 0.6},
		"live":  {"kind": "realtime", "cost_per_1k_input_tokens": 0.001, "cost_per_1k_output_tokens": 0.005},
	} {
		m["alias"], m["provider_slug"], m["real_model_id"] = alias, "fakemedia", alias
		g.admin("POST", "/admin/models", m)
	}

	ctx := context.Background()
	cipher, err := credentials.NewCipher(cfg.MasterKey)
	if err != nil {
		t.Fatal(err)
	}
	issuers, _ := auth.ParseIssuers(cfg.AuthIssuers)
	verifier, err := auth.NewConfiguredVerifier(ctx, "", "", nil, issuers)
	if err != nil {
		t.Fatal(err)
	}
	creds := credentials.NewRepo(g.pool, cipher, time.Minute)
	repo := models.NewRepo(g.pool, time.Minute)
	image, video, realtime := &fakeMedia{}, &fakeVideo{}, &fakeRealtime{}
	speech := &fakeMedia{}
	registry := modal.NewRegistry(creds, repo)
	registry.RegisterImage("fakemedia", image)
	registry.RegisterAudio("fakemedia", speech)
	registry.RegisterVideo("fakemedia", video)
	registry.RegisterRealtime("fakemedia", realtime)

	newServer := func(user string, usd float64) (*httptest.Server, []string) {
		t.Helper()
		g.admin("PUT", "/admin/quota/users/"+user, map[string]any{"plan_id": "payg"})
		g.admin("POST", "/admin/quota/users/"+user+"/wallet", map[string]any{"amount_usd": usd})
		plans := quota.NewRegistry(g.pool, time.Minute, time.Minute)
		if err := plans.ReloadPlans(ctx); err != nil {
			t.Fatal(err)
		}
		engine := quota.NewEngine(g.pool, plans)
		if err := engine.Boot(ctx); err != nil {
			t.Fatal(err)
		}
		recorder := usage.NewRecorder(db.NewUsageRepo(g.pool), 1, 64)
		mc := modalcfg.Load()
		srv := httptest.NewServer(modalserver.New(mc, modalserver.Deps{Verifier: verifier, Registry: registry, Models: repo, Credentials: creds,
			QuotaEngine: engine, Recorder: recorder, PlansReg: plans}).Handler)
		t.Cleanup(func() { srv.Close(); recorder.Shutdown() })
		return srv, bearer(id.token(t, user, "scope", "audio:write images:write videos:write realtime:write"))
	}
	left := func(user string) float64 {
		var usd float64
		_ = g.pool.QueryRow(ctx, `SELECT overage_balance_usd FROM gateway_user_plans WHERE user_id = $1`, user).Scan(&usd)
		return usd
	}
	settled := func(t *testing.T, user string, start float64, provider *spend) {
		t.Helper()
		spent, calls := provider.total()
		if calls == 0 || spent > start+1e-9 {
			t.Fatalf("%d calls, $%.4f charged to a $%.2f balance", calls, spent, start)
		}
		eventually(t, fmt.Sprintf("$%.4f taken from the wallet, $%.4f left", spent, left(user)), func() bool {
			return math.Abs(left(user)-(start-spent)) < 1e-6
		})
	}
	post := func(srv *httptest.Server, path, body string, headers ...string) int {
		req, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(body))
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	hangUp := func(srv *httptest.Server, path, body string, after time.Duration, headers ...string) {
		c, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n", path, len(body))
		for i := 0; i+1 < len(headers); i += 2 {
			fmt.Fprintf(c, "%s: %s\r\n", headers[i], headers[i+1])
		}
		fmt.Fprintf(c, "\r\n%s", body)
		time.Sleep(after)
		c.Close()
	}

	t.Run("a burst of images", func(t *testing.T) {
		image.spend.usd, image.spend.calls = 0, 0
		srv, who := newServer("ana", 0.10)
		together(20, func(int) { post(srv, "/v1/images/generations", `{"model":"img","prompt":"p"}`, who...) })
		settled(t, "ana", 0.10, &image.spend)
	})
	t.Run("many images in one call", func(t *testing.T) {
		image.spend.usd, image.spend.calls = 0, 0
		srv, who := newServer("bob", 0.10)
		if code := post(srv, "/v1/images/generations", `{"model":"img","prompt":"p","n":10}`, who...); code != 402 {
			t.Fatalf("ten images on two images' worth: %d", code)
		}
		if _, calls := image.total(); calls != 0 {
			t.Fatal("the request left")
		}
	})
	t.Run("an image followed live, then abandoned", func(t *testing.T) {
		image.spend.usd, image.spend.calls = 0, 0
		srv, who := newServer("cat", 0.50)
		live := append([]string{"Accept", "text/event-stream"}, who...)
		post(srv, "/v1/images/generations", `{"model":"img","prompt":"p"}`, live...)
		hangUp(srv, "/v1/images/generations", `{"model":"img","prompt":"p"}`, 30*time.Millisecond, who...)
		eventually(t, "both images are made", func() bool { _, n := image.total(); return n == 2 })
		settled(t, "cat", 0.50, &image.spend)
	})
	t.Run("speech nobody listens to", func(t *testing.T) {
		srv, who := newServer("dan", 0.50)
		hangUp(srv, "/v1/audio/speech", `{"model":"voice","input":"`+strings.Repeat("a", 2000)+`"}`, 50*time.Millisecond, who...)
		settled(t, "dan", 0.50, &speech.spend)
	})
	t.Run("a burst of videos", func(t *testing.T) {
		srv, who := newServer("eve", 0.20)
		together(10, func(int) {
			post(srv, "/v1/videos/generations", `{"model":"clip","prompt":"p","duration":8}`, who...)
		})
		settled(t, "eve", 0.20, &video.spend)
	})
	t.Run("a realtime session stops when the balance is spent", func(t *testing.T) {
		srv, who := newServer("fay", 0.10)
		h := http.Header{}
		h.Set(who[0], who[1])
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/realtime?model=live", &websocket.DialOptions{HTTPHeader: h})
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow()
		for i := 0; i < 30; i++ {
			if c.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create"}`)) != nil {
				break
			}
			if _, _, err := c.Read(ctx); err != nil {
				break
			}
		}
		if _, calls := realtime.total(); calls < 2 || calls > 4 {
			t.Fatalf("%d responses on a balance worth three", calls)
		}
		settled(t, "fay", 0.10, &realtime.spend)
	})
}
