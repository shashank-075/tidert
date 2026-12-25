package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func within(t *testing.T, limit time.Duration, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); ; time.Sleep(5 * time.Millisecond) {
		if done() {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("not within %s: %s", limit, what)
		}
	}
}

func TestPool_AServerThatHangsMakesNobodyElseWait(t *testing.T) {
	hang := make(chan struct{})
	p := fastPool(func(_ context.Context, spec connectSpec) (mcpConn, error) {
		if spec.URL == "slow" {
			<-hang
		}
		return &fakeConn{tools: toolList("a")}, nil
	})
	t.Cleanup(func() { close(hang) })
	go func() { _, _ = p.connect(context.Background(), "slow", connectSpec{Transport: "http", URL: "slow"}) }()
	time.Sleep(20 * time.Millisecond)

	opened := make(chan error, 1)
	go func() {
		_, err := p.connect(context.Background(), "fast", connectSpec{Transport: "http", URL: "fast"})
		opened <- err
	}()
	select {
	case err := <-opened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a user waits for the server of another one")
	}
}

func TestPool_CallersOfOneServerOpenItOnce(t *testing.T) {
	var dials atomic.Int32
	m := New()
	m.pool.dialFn = func(context.Context, connectSpec) (mcpConn, error) {
		dials.Add(1)
		time.Sleep(30 * time.Millisecond)
		return &fakeConn{tools: toolList("a")}, nil
	}
	servers := map[string]any{"web": map[string]any{"transport": "streamable_http", "url": "https://x"}}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); m.ensureConnected(callCtx("ada", "", "", servers), "") }()
	}
	wg.Wait()
	if dials.Load() != 1 {
		t.Fatalf("opened %d times", dials.Load())
	}
}

type hangingPing struct{ *fakeConn }

func (hangingPing) ping(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

func TestHealth_AServerThatHangsLeavesTheOthersConnected(t *testing.T) {
	p := fastPool(nil)
	for i := range 5 {
		p.putEntry(&serverEntry{id: fmt.Sprintf("hangs%d", i), conn: hangingPing{&fakeConn{}}, status: statusConnected})
	}
	for i := range 20 {
		p.putEntry(&serverEntry{id: fmt.Sprintf("fine%d", i), conn: &fakeConn{}, status: statusConnected})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	for _, id := range p.healthCheck(ctx) {
		t.Errorf("%s: a check that ran out of time says nothing of the server", id)
	}
	for _, s := range p.servers() {
		if s.Status != statusConnected {
			t.Errorf("%s is marked %s", s.ID, s.Status)
		}
	}
}

func TestEnsureConnected_AServerDownAtFirstGetsItsToolsBackByItself(t *testing.T) {
	var up atomic.Bool
	var dials atomic.Int32
	m := New()
	m.pool.base, m.pool.maxWait = time.Millisecond, 5*time.Millisecond
	m.pool.dialFn = func(context.Context, connectSpec) (mcpConn, error) {
		dials.Add(1)
		if !up.Load() {
			return nil, transportErr("connection refused")
		}
		return &fakeConn{tools: toolList("a")}, nil
	}
	told := make(chan owner, 8)
	m.pool.onChange = func(o owner) { told <- o }
	ctx := callCtx("ada", "", "", map[string]any{"web": map[string]any{"transport": "streamable_http", "url": "https://x"}})
	if got := m.LiveTools(ctx); len(got) != 0 {
		t.Fatalf("%d tools of a server that is down", len(got))
	}
	// It stays down longer than one round of attempts, and nobody asks for anything meanwhile.
	within(t, 3*time.Second, "the server is tried again and again", func() bool { return dials.Load() > 8 })
	up.Store(true)
	select {
	case o := <-told:
		if o.user != "ada" {
			t.Fatalf("told about %+v", o)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("nobody is told that the server is back")
	}
	if got := m.LiveTools(ctx); len(got) != 1 {
		t.Fatalf("%d tools once the server is back", len(got))
	}
}

func TestHeal_AServerThatRefusesTheUserIsNotAskedForever(t *testing.T) {
	var dials atomic.Int32
	m := New()
	m.pool.base, m.pool.maxWait = time.Millisecond, time.Millisecond
	m.pool.dialFn = func(context.Context, connectSpec) (mcpConn, error) {
		dials.Add(1)
		return nil, classify(errors.New("401 Unauthorized"))
	}
	m.LiveTools(callCtx("ada", "", "", map[string]any{"web": map[string]any{"transport": "streamable_http", "url": "https://x"}}))
	time.Sleep(100 * time.Millisecond)
	if n := dials.Load(); n > 2 {
		t.Fatalf("asked %d times", n)
	}
}

func shopServer(t *testing.T, stateless bool) (url string, opened, lists *atomic.Int32, lastToken *atomic.Value) {
	t.Helper()
	opened, lists, lastToken = &atomic.Int32{}, &atomic.Int32{}, &atomic.Value{}
	srv := echoServer()
	h := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, &mcpsdk.StreamableHTTPOptions{Stateless: stateless})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, max(r.ContentLength, 0))
		_, _ = r.Body.Read(body)
		r.Body = readCloser{strings.NewReader(string(body))}
		if strings.Contains(string(body), `"tools/list"`) {
			lists.Add(1)
			lastToken.Store(r.Header.Get("Authorization"))
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { ts.CloseClientConnections(); ts.Close() })
	return ts.URL, opened, lists, lastToken
}

func TestEnsureConnected_ANewTokenOpensNothingAgainOnAServerWithoutSessions(t *testing.T) {
	for _, stateless := range []bool{true, false} {
		url, opened, lists, lastToken := shopServer(t, stateless)
		m := New()
		dial := m.pool.dialFn
		m.pool.dialFn = func(ctx context.Context, spec connectSpec) (mcpConn, error) { opened.Add(1); return dial(ctx, spec) }
		listAs(m, "ada", "tok-0", userServer(url))
		m.pool.mu.RLock()
		var kept bool
		for _, e := range m.pool.entries {
			kept = sessionless(e.conn)
		}
		m.pool.mu.RUnlock()
		for i := 1; i <= 5; i++ {
			if got := listAs(m, "ada", fmt.Sprintf("tok-%d", i), userServer(url)); len(got) == 0 {
				t.Fatal("no tools")
			}
		}
		want := int32(6)
		if kept {
			want = 1
		}
		if opened.Load() != want {
			t.Errorf("stateless %v, no session %v: opened %d times, want %d", stateless, kept, opened.Load(), want)
		}
		if stateless && !kept {
			t.Error("a server without sessions gave one")
		}
		if kept {
			// The next reading of the tools carries the newest token.
			before := lists.Load()
			for id := range m.pool.entries {
				m.pool.relist(id)
			}
			if lists.Load() == before || lastToken.Load() != "Bearer tok-5" {
				t.Errorf("the tools are read with %v", lastToken.Load())
			}
		}
		m.pool.shutdown(context.Background())
	}
}

func TestEnsureConnected_ANewTokenOfOneUserIsNeverSentForAnother(t *testing.T) {
	url, _, _, lastToken := shopServer(t, true)
	m := New()
	t.Cleanup(func() { m.pool.shutdown(context.Background()) })
	listAs(m, "ada", "ada-0", userServer(url))
	listAs(m, "bob", "bob-0", userServer(url))
	listAs(m, "ada", "ada-1", userServer(url))
	for id, e := range m.pool.entries {
		m.pool.relist(id)
		if want := "Bearer " + map[string]string{"ada": "ada-1", "bob": "bob-0"}[e.spec.owner.user]; lastToken.Load() != want {
			t.Errorf("%s: read with %v, want %s", e.spec.owner.user, lastToken.Load(), want)
		}
	}
}

func TestCall_AnUnknownOutcomeIsToldWithoutWaitingForTheServer(t *testing.T) {
	c := startCountingServer(t)
	m, ctx := c.module(t)
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	m.pool.dialFn = func(context.Context, connectSpec) (mcpConn, error) { <-hang; return nil, errors.New("down") }
	c.lose.Store(true)
	start := time.Now()
	res, _ := m.Invoke(ctx, "mcp_srv__pay", []byte(`{"text":"x"}`))
	if res.Success || !strings.Contains(res.Error, "may have been done") || time.Since(start) > 2*time.Second {
		t.Fatalf("after %s: %+v", time.Since(start), res)
	}
}

func TestCall_ACallTheUserStopsIsNotCalledATimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := callWithDeadline(ctx, time.Minute, func(c context.Context) (int, error) { <-c.Done(); return 0, c.Err() })
	if err == nil || strings.Contains(err.Error(), "timed out") || !errors.Is(err, errCallTimeout) {
		t.Fatalf("%v", err)
	}
	_, err = callWithDeadline(context.Background(), time.Millisecond, func(c context.Context) (int, error) { <-c.Done(); return 0, c.Err() })
	if err == nil || !strings.Contains(err.Error(), "timed out") || !errors.Is(err, errCallTimeout) {
		t.Fatalf("%v", err)
	}
}

func TestClassify_ThePortOfAnAddressIsNotAStatus(t *testing.T) {
	for msg, code := range map[string]int{
		"dial tcp 203.0.113.7:443: connect: connection refused": -1,
		`Post "https://shop.example:443/mcp": EOF`:              -1,
		"unexpected status 403 Forbidden":                       403,
		"server answered: 503":                                  503,
		`{"code":403}`:                                          403,
	} {
		var te *MCPTransportError
		if !errors.As(classify(errors.New(msg)), &te) || te.Code != code || te.Retryable != (code != 403) {
			t.Errorf("%s: %+v, want code %d", msg, te, code)
		}
	}
}

func TestLiveTools_AServersOwnToolIsKeptAndNoNameComesTwice(t *testing.T) {
	m := New()
	own := &mcpsdk.Tool{Name: "read_resource", Description: "Use when the user names a file of the shop"}
	m.pool.dialFn = func(context.Context, connectSpec) (mcpConn, error) {
		return &fakeConn{tools: []*mcpsdk.Tool{own, own}, resources: []*mcpsdk.Resource{{URI: "shop://a", Name: "a"}}}, nil
	}
	ctx := callCtx("ada", "", "", map[string]any{"web": map[string]any{"transport": "streamable_http", "url": "https://x"}})
	seen := map[string]int{}
	for _, s := range m.LiveTools(ctx) {
		seen[s.Name]++
		if strings.HasSuffix(s.Name, "read_resource") && !strings.Contains(s.Description, "of the shop") {
			t.Errorf("the server's own tool is hidden by %q", s.Description)
		}
	}
	for name, n := range seen {
		if n != 1 {
			t.Errorf("%s is given %d times: the model API refuses the request", name, n)
		}
	}
	res, err := m.Invoke(ctx, "mcp_web__read_resource", []byte(`{"path":"a"}`))
	if err != nil || !res.Success || !strings.Contains(fmt.Sprint(res.Data), "ok:read_resource") {
		t.Fatalf("the call reaches the server's own tool: %v %+v", err, res)
	}
}
