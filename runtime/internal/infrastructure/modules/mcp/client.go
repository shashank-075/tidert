package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/runtime/internal/platform/procattr"
	"github.com/tidert/tidert/runtime/internal/platform/safehttp"
	"github.com/tidert/tidert/runtime/pkg/module"
)

const (
	clientName    = "tide"
	clientVersion = "1.0.0"
)

type connectSpec struct {
	Transport string
	Command   string
	Args      []string
	Env       map[string]string
	URL       string
	Headers   map[string]string
	Timeout   time.Duration
	AuthFP    string
	// auth is the Authorization header of an open connection's own requests. It changes when the token is renewed.
	auth  *atomic.Pointer[string]
	owner owner
	// screens tells the server that its screens can be shown.
	screens bool
	// changed is told each time the server says that its tools changed.
	changed func()
}

// digest identifies the settings a connection was opened with.
func (s connectSpec) digest() string {
	raw, _ := json.Marshal(struct {
		Transport, Command, URL string
		Args                    []string
		Env, Headers            map[string]string
		Screens                 bool `json:",omitempty"`
	}{s.Transport, s.Command, s.URL, s.Args, s.Env, s.Headers, s.screens})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

type conn struct {
	session  *mcpsdk.ClientSession
	followed *followedCalls
}

func buildTransport(spec connectSpec) (mcpsdk.Transport, error) {
	switch normTransport(spec.Transport) {
	case "stdio":
		if spec.Command == "" {
			return nil, transportErr("stdio transport requires a command")
		}
		command, args := wrapPython(spec.Command, spec.Args)
		cmd := exec.Command(command, args...)
		cmd.Env = buildSafeEnv(spec.Env)
		procattr.DieWithParent(cmd)
		return &mcpsdk.CommandTransport{Command: cmd}, nil
	case "streamable_http":
		if spec.URL == "" {
			return nil, transportErr("http transport requires a url")
		}
		t := &mcpsdk.StreamableClientTransport{Endpoint: spec.URL, HTTPClient: headerClient(spec.Headers, spec.auth), DisableStandaloneSSE: true}
		return t, nil
	case "sse":
		if spec.URL == "" {
			return nil, transportErr("sse transport requires a url")
		}
		return &mcpsdk.SSEClientTransport{Endpoint: spec.URL, HTTPClient: headerClient(spec.Headers, nil)}, nil
	default:
		return nil, transportErr("unknown transport %q", spec.Transport)
	}
}

func normTransport(t string) string {
	switch t {
	case "", "stdio":
		return "stdio"
	case "http", "streamable_http":
		return "streamable_http"
	case "sse":
		return "sse"
	default:
		return t
	}
}

// allPages reads a list to its last page. When a page fails, it returns what the pages before it held, with the error. A
// server that hands out a cursor it already gave has nothing new to say.
func allPages[T any](page func(cursor string) ([]T, string, error)) ([]T, error) {
	var all []T
	seen := map[string]bool{"": true}
	for cursor := ""; ; {
		items, next, err := page(cursor)
		if err != nil {
			return all, err
		}
		all = append(all, items...)
		if seen[next] {
			return all, nil
		}
		seen[next] = true
		cursor = next
	}
}

func (c *conn) listTools(ctx context.Context) ([]*mcpsdk.Tool, error) {
	return allPages(func(cursor string) ([]*mcpsdk.Tool, string, error) {
		res, err := c.session.ListTools(ctx, &mcpsdk.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, "", classify(err)
		}
		return res.Tools, res.NextCursor, nil
	})
}

func (c *conn) callTool(ctx context.Context, name string, args any) (*mcpsdk.CallToolResult, error) {
	var status atomic.Int32
	params := &mcpsdk.CallToolParams{Meta: maps.Clone(callMetaFrom(ctx)), Name: name, Arguments: args}
	answersOf(ctx, params)
	defer c.followed.follow(ctx, params)()
	res, err := c.session.CallTool(context.WithValue(ctx, httpStatusKey{}, &status), params)
	if err != nil {
		return nil, classifyCall(err, int(status.Load()))
	}
	return res, nil
}

func (c *conn) listResources(ctx context.Context) ([]*mcpsdk.Resource, error) {
	return allPages(func(cursor string) ([]*mcpsdk.Resource, string, error) {
		res, err := c.session.ListResources(ctx, &mcpsdk.ListResourcesParams{Cursor: cursor})
		if err != nil {
			return nil, "", classify(err)
		}
		return res.Resources, res.NextCursor, nil
	})
}

func (c *conn) listPrompts(ctx context.Context) ([]*mcpsdk.Prompt, error) {
	return allPages(func(cursor string) ([]*mcpsdk.Prompt, string, error) {
		res, err := c.session.ListPrompts(ctx, &mcpsdk.ListPromptsParams{Cursor: cursor})
		if err != nil {
			return nil, "", classify(err)
		}
		return res.Prompts, res.NextCursor, nil
	})
}

func (c *conn) getPrompt(ctx context.Context, name string, args map[string]string) (*mcpsdk.GetPromptResult, error) {
	res, err := c.session.GetPrompt(ctx, &mcpsdk.GetPromptParams{Name: name, Arguments: args})
	if err != nil {
		return nil, classify(err)
	}
	if res.NeedsInput() {
		return nil, errAsksElsewhere
	}
	return res, nil
}

func (c *conn) readResource(ctx context.Context, uri string) (*mcpsdk.ReadResourceResult, error) {
	res, err := c.session.ReadResource(ctx, &mcpsdk.ReadResourceParams{URI: uri})
	if err != nil {
		return nil, classify(err)
	}
	if res.NeedsInput() {
		return nil, errAsksElsewhere
	}
	return res, nil
}

func (c *conn) close() error {
	if c.session == nil {
		return nil
	}
	return c.session.Close()
}

var (
	mcpTransportOnce sync.Once
	mcpTransport     *http.Transport
)

func mcpHTTPTransport() *http.Transport {
	mcpTransportOnce.Do(func() { mcpTransport = newMCPTransport() })
	return mcpTransport
}

// newMCPTransport puts no ceiling on the connections to one server: a call beyond it would wait for another to end.
// The connections of a busy moment are kept for the next one, which then pays no new TLS handshake.
func newMCPTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           safehttp.DialContext(),
		ForceAttemptHTTP2:     true,
		MaxIdleConnsPerHost:   1024,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
}

func headerClient(headers map[string]string, auth *atomic.Pointer[string]) *http.Client {
	return &http.Client{Transport: &headerRoundTripper{base: mcpHTTPTransport(), headers: headers, auth: auth}}
}

// sessionless says whether nothing on the server ties the connection to the token it was opened with.
func sessionless(c mcpConn) bool {
	if s, ok := c.(*sharedConn); ok {
		c = s.mcpConn
	}
	real, ok := c.(*conn)
	return ok && real.session.ID() == ""
}

// removed stands for the token of a connection whose user no longer has one. What the connection still sends by itself,
// to follow the server's changes or to say goodbye, would carry that token: it is not sent.
var removed = new(string)

var errTokenRemoved = errors.New("mcp: the user's token was removed")

type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
	auth    *atomic.Pointer[string]
}

func (h *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	for k, v := range h.headers {
		req.Header.Set(k, v)
	}
	ac, own := module.AuthContextFrom(req.Context())
	own = own && ac.Token != ""
	if h.auth != nil {
		v := h.auth.Load()
		if v == removed && !own {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, errTokenRemoved
		}
		if v != nil && *v != "" {
			req.Header.Set("Authorization", *v)
		}
	}
	if own {
		scheme := ac.TokenType
		if scheme == "" || strings.EqualFold(scheme, "bearer") {
			scheme = "Bearer"
		}
		req.Header.Set("Authorization", scheme+" "+ac.Token)
	}
	resp, err := h.base.RoundTrip(req)
	if status, ok := req.Context().Value(httpStatusKey{}).(*atomic.Int32); ok && resp != nil {
		status.Store(int32(resp.StatusCode))
	}
	return resp, err
}

// httpStatusKey carries where the HTTP status of a call's answer is written: the library reports a refusal as text.
type httpStatusKey struct{}

type callMetaKey struct{}

func withCallMeta(ctx context.Context, meta mcpsdk.Meta) context.Context {
	if len(meta) == 0 {
		return ctx
	}
	return context.WithValue(ctx, callMetaKey{}, meta)
}

func callMetaFrom(ctx context.Context) mcpsdk.Meta {
	meta, _ := ctx.Value(callMetaKey{}).(mcpsdk.Meta)
	return meta
}
