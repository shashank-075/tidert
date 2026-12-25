package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type recordingServer struct {
	mu   sync.Mutex
	seen []string
	url  string
}

func (r *recordingServer) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := r.seen
	r.seen = nil
	return seen
}

func echoServer() *mcpsdk.Server {
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "echo", Version: "1"}, nil)
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "echo", Description: "echoes"},
		func(context.Context, *mcpsdk.CallToolRequest, struct{}) (*mcpsdk.CallToolResult, any, error) {
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "done"}}}, nil, nil
		})
	return srv
}

func startRecording(t *testing.T, sessions bool) *recordingServer {
	t.Helper()
	srv := echoServer()
	h := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv },
		&mcpsdk.StreamableHTTPOptions{Stateless: !sessions, JSONResponse: true})
	r := &recordingServer{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(body))
		var msg struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &msg)
		r.mu.Lock()
		r.seen = append(r.seen, req.Method+" "+msg.Method)
		r.mu.Unlock()
		h.ServeHTTP(w, req)
	}))
	t.Cleanup(ts.Close)
	r.url = ts.URL
	t.Cleanup(func() { older.forget(connectSpec{Transport: "http", URL: r.url}.server()) })
	return r
}

func connected(t *testing.T, spec connectSpec) *conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	c, err := dial(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.close() })
	return c
}

func TestProtocol_AModernServerIsCalledWithoutASession(t *testing.T) {
	r := startRecording(t, false)
	c := connected(t, connectSpec{Transport: "http", URL: r.url})
	if v := c.session.InitializeResult().ProtocolVersion; v != statelessProtocol {
		t.Fatalf("spoke %s, want %s", v, statelessProtocol)
	}
	if got := r.take(); !slices.Equal(got, []string{"POST server/discover"}) {
		t.Errorf("connecting sent %v, want one request", got)
	}
	if res, err := c.callTool(t.Context(), "echo", map[string]any{}); err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if got := r.take(); !slices.Equal(got, []string{"POST tools/call"}) {
		t.Errorf("a call sent %v, want one request", got)
	}
	if err := c.ping(t.Context()); err != nil {
		t.Errorf("a server that answers is reported as gone: %v", err)
	}
}

func TestProtocol_AnOlderServerIsAskedOnceThenOpensWithItsHandshake(t *testing.T) {
	r := startRecording(t, true)
	spec := connectSpec{Transport: "http", URL: r.url}
	c := connected(t, spec)
	if v := c.session.InitializeResult().ProtocolVersion; v != handshakeProtocol {
		t.Fatalf("spoke %s, want %s", v, handshakeProtocol)
	}
	if got := r.take(); !slices.Contains(got, "POST server/discover") {
		t.Errorf("the first connection sent %v, want it to look for the newest revision", got)
	}
	again := connected(t, spec)
	if got := r.take(); slices.Contains(got, "POST server/discover") {
		t.Errorf("the second connection sent %v, want the handshake at once", got)
	}
	if res, err := again.callTool(t.Context(), "echo", map[string]any{}); err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	if err := again.ping(t.Context()); err != nil {
		t.Errorf("ping: %v", err)
	}
}

func TestProtocol_ALocalServerThatStopsOnAnUnknownFirstMessageStillConnects(t *testing.T) {
	spec := connectSpec{
		Transport: "stdio", Command: os.Args[0], Args: []string{"-test.run=^TestStrictLocalServer$"},
		Env: map[string]string{"STRICT_LOCAL_SERVER": "1"},
	}
	t.Cleanup(func() { older.forget(spec.server()) })
	c := connected(t, spec)
	if res, err := c.callTool(t.Context(), "echo", map[string]any{}); err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
}

// TestStrictLocalServer is the process of the test above, not a test.
func TestStrictLocalServer(t *testing.T) {
	if os.Getenv("STRICT_LOCAL_SERVER") == "" {
		t.Skip("started by TestProtocol_ALocalServerThatStopsOnAnUnknownFirstMessageStillConnects")
	}
	in := bufio.NewReader(os.Stdin)
	first, err := in.ReadString('\n')
	if err != nil || !strings.Contains(first, `"initialize"`) {
		os.Exit(1)
	}
	_ = echoServer().Run(context.Background(), &mcpsdk.IOTransport{
		Reader: io.NopCloser(io.MultiReader(strings.NewReader(first), in)), Writer: os.Stdout,
	})
	os.Exit(0)
}

func TestOlderServers_AreAskedAgainAfterAnHour(t *testing.T) {
	now := time.Now()
	o := &olderServers{until: map[string]time.Time{}, now: func() time.Time { return now }}
	if o.known("a") {
		t.Fatal("nothing is known yet")
	}
	o.remember("a")
	if !o.known("a") || o.known("b") {
		t.Fatal("only the server that was remembered is known")
	}
	now = now.Add(olderServerFor)
	if o.known("a") {
		t.Fatal("a server that may have been updated is asked again")
	}
}
