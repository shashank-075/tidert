package bifrost

import (
	"context"
	"testing"
	"time"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/traceid"
)

func TestAttributionHeadersCarryTheAppOrigin(t *testing.T) {
	bc, cancel := schemas.NewBifrostContextWithTimeout(context.Background(), time.Second)
	defer cancel()
	setAttributionHeaders(bc, "my-agent", "studio", "s1", "main", "", "")
	hdrs, _ := bc.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	if got := hdrs["X-Runtime-App-Origin"]; len(got) != 1 || got[0] != "studio" {
		t.Fatalf("origin header = %v", got)
	}
	if got := hdrs["X-Runtime-App-Id"]; len(got) != 1 || got[0] != "my-agent" {
		t.Fatalf("app header = %v", got)
	}

	bc2, cancel2 := schemas.NewBifrostContextWithTimeout(context.Background(), time.Second)
	defer cancel2()
	setAttributionHeaders(bc2, "my-agent", "", "", "", "", "")
	hdrs2, _ := bc2.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	if _, ok := hdrs2["X-Runtime-App-Origin"]; ok {
		t.Fatal("no origin must mean no header")
	}
}

func TestEndUserHeaderOnlyForEndUsers(t *testing.T) {
	bc, cancel := schemas.NewBifrostContextWithTimeout(context.Background(), time.Second)
	defer cancel()
	setAttributionHeaders(bc, "my-agent", "", "s1", "", "", "")
	setEndUserHeader(bc, "eu_42")
	hdrs, _ := bc.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	if got := hdrs["X-Runtime-End-User"]; len(got) != 1 || got[0] != "eu_42" {
		t.Fatalf("end user header = %v", got)
	}
	if got := hdrs["X-Runtime-App-Id"]; len(got) != 1 {
		t.Fatal("existing attribution headers must be kept")
	}

	bc2, cancel2 := schemas.NewBifrostContextWithTimeout(context.Background(), time.Second)
	defer cancel2()
	setEndUserHeader(bc2, "user-1")
	if hdrs2, _ := bc2.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string); hdrs2["X-Runtime-End-User"] != nil {
		t.Fatal("a TideRT user must never be sent as an end user")
	}
}

func TestAttributionWithTheAppsOwnKey(t *testing.T) {
	svc := &Service{}
	headers := func(req *llm.ChatRequest) map[string][]string {
		bc, cancel, route := svc.buildContext(context.Background(), req, time.Second)
		defer cancel()
		defer releaseRouteInfo(route)
		hdrs, _ := bc.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
		return hdrs
	}
	req := &llm.ChatRequest{BYOK: true, APIKey: "k", BaseURL: "https://gw.example/v1", AppID: "assistant", SessionID: "s1", UserID: "host:42"}
	if h := headers(req); h["X-Runtime-App-Id"] != nil || h["X-Runtime-End-User"] != nil {
		t.Fatalf("the app's own key without attribution must send nothing: %v", h)
	}
	req.Attribution = true
	h := headers(req)
	for name, want := range map[string]string{"X-Runtime-App-Id": "assistant", "X-Runtime-Session-Id": "s1", "X-Runtime-End-User": "host:42"} {
		if got := h[name]; len(got) != 1 || got[0] != want {
			t.Fatalf("%s = %v, want %q", name, got, want)
		}
	}
}

func TestTheConfiguredGatewayMayBeOnAPrivateNetwork(t *testing.T) {
	cfg, err := newAccount(Config{GatewayURL: "http://gateway.internal:8002/v1"}).GetConfigForProvider(schemas.OpenAI)
	if err != nil || cfg.NetworkConfig.BaseURL != "http://gateway.internal:8002" || !cfg.NetworkConfig.AllowPrivateNetwork {
		t.Fatalf("the daemon's own gateway is reached on its private address: %+v %v", cfg.NetworkConfig, err)
	}
	cfg, _ = newAccount(Config{}).GetConfigForProvider(schemas.OpenAI)
	if cfg.NetworkConfig.AllowPrivateNetwork {
		t.Fatal("an app's own endpoint stays off private addresses")
	}
}

func TestEachEnvironmentNamesItsAppsForTheGateway(t *testing.T) {
	headers := func(svc *Service) map[string][]string {
		bc, cancel, route := svc.buildContext(context.Background(), &llm.ChatRequest{AppID: "assistant", UserJWT: "t"}, time.Second)
		defer cancel()
		defer releaseRouteInfo(route)
		hdrs, _ := bc.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
		return hdrs
	}
	if got := headers(&Service{cfg: Config{AppNamespace: "production"}})["X-Runtime-App-Id"]; len(got) != 1 || got[0] != "production/assistant" {
		t.Fatalf("app header = %v", got)
	}
	if got := headers(&Service{})["X-Runtime-App-Id"]; len(got) != 1 || got[0] != "assistant" {
		t.Fatalf("without a namespace the app keeps its id: %v", got)
	}
}

func TestAModelCallOfATurnSendsItsTraceParentNextToTheAttribution(t *testing.T) {
	bc, cancel := schemas.NewBifrostContextWithTimeout(context.Background(), time.Second)
	defer cancel()
	setAttributionHeaders(bc, "my-agent", "", "s1", "main", "", "step-1")
	tp := traceid.TraceParent("s1", "turn-1", "")
	setTraceParent(bc, tp)
	hdrs, _ := bc.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	if got := hdrs["traceparent"]; len(got) != 1 || got[0] != tp {
		t.Fatalf("traceparent = %v", got)
	}
	if got := hdrs["X-Runtime-Session-Id"]; len(got) != 1 || got[0] != "s1" {
		t.Fatalf("the session header was lost: %v", got)
	}

	bc2, cancel2 := schemas.NewBifrostContextWithTimeout(context.Background(), time.Second)
	defer cancel2()
	setTraceParent(bc2, "")
	if hdrs2, _ := bc2.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string); hdrs2["traceparent"] != nil {
		t.Fatal("a call outside a turn sent a traceparent")
	}
}

func TestRunHeaders_VersionAndExperimentRideEveryCallWithoutAllocating(t *testing.T) {
	s := &Service{runHeaders: runHeaders(Config{Experiment: "memory-tree", ExperimentVariant: "recall-on"})}
	bc, cancel := schemas.NewBifrostContextWithTimeout(context.Background(), time.Second)
	defer cancel()
	setAttributionHeaders(bc, "app", "", "s1", "", "", "")
	s.setRunHeaders(bc)
	hdrs, _ := bc.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	if hdrs["X-Runtime-Experiment"][0] != "memory-tree" || hdrs["X-Runtime-Variant"][0] != "recall-on" || hdrs["X-Runtime-Version"][0] == "" || hdrs["X-Runtime-Session-Id"][0] != "s1" {
		t.Fatalf("headers = %v", hdrs)
	}
	if n := testing.AllocsPerRun(100, func() { s.setRunHeaders(bc) }); n != 0 {
		t.Fatalf("adding the run headers allocates %v times per call", n)
	}
	plain := &Service{runHeaders: runHeaders(Config{})}
	bc2, cancel2 := schemas.NewBifrostContextWithTimeout(context.Background(), time.Second)
	defer cancel2()
	setAttributionHeaders(bc2, "app", "", "", "", "", "")
	plain.setRunHeaders(bc2)
	hdrs2, _ := bc2.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
	if _, ok := hdrs2["X-Runtime-Experiment"]; ok {
		t.Fatal("a daemon outside an experiment tags its calls with one")
	}
}

// A one-shot request (a summary, a title) is never read back: the runtime asks the gateway to add no cache marker,
// so the call does not pay to write the cache. A turn of the conversation keeps its cache.
func TestAOneShotRequestAsksTheGatewayForNoCache(t *testing.T) {
	svc := &Service{}
	headers := func(oneShot bool) map[string][]string {
		bc, cancel, route := svc.buildContext(context.Background(), &llm.ChatRequest{AppID: "assistant", UserJWT: "t", OneShot: oneShot}, time.Second)
		defer cancel()
		defer releaseRouteInfo(route)
		hdrs, _ := bc.Value(schemas.BifrostContextKeyExtraHeaders).(map[string][]string)
		return hdrs
	}
	if got := headers(true)["X-Runtime-Prompt-Cache"]; len(got) != 1 || got[0] != "off" {
		t.Fatalf("one-shot: Prompt-Cache = %v, want off", got)
	}
	if got := headers(false)["X-Runtime-Prompt-Cache"]; got != nil {
		t.Fatalf("a conversation turn must keep its cache: Prompt-Cache = %v", got)
	}
	if got := headers(true)["X-Runtime-App-Id"]; len(got) != 1 {
		t.Fatal("the attribution headers stay")
	}
}
