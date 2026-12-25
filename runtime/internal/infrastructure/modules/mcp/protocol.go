package mcp

import (
	"context"
	"strings"
	"sync"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// statelessProtocol is the first revision without sessions: no handshake, no ping, one request per call.
	statelessProtocol = "2026-07-28"
	// handshakeProtocol is the last revision that opens with a handshake.
	handshakeProtocol = "2025-11-25"

	olderServerFor = time.Hour
	olderServerMax = 4096
)

// olderServers remembers the servers that only speak the revisions with a handshake. A new connection to one of them
// opens with the handshake at once, instead of a question it cannot answer. A server is asked again after an hour, so
// that one that was updated is found.
type olderServers struct {
	mu    sync.Mutex
	until map[string]time.Time
	now   func() time.Time
}

var older = &olderServers{until: map[string]time.Time{}, now: time.Now}

func (o *olderServers) known(server string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.now().Before(o.until[server])
}

func (o *olderServers) remember(server string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.until) >= olderServerMax {
		clear(o.until)
	}
	o.until[server] = o.now().Add(olderServerFor)
}

func (o *olderServers) forget(server string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.until, server)
}

// server names what a connection reaches, whoever opens it.
func (s connectSpec) server() string {
	return strings.Join(append([]string{normTransport(s.Transport), s.URL, s.Command}, s.Args...), "\x00")
}

func dial(ctx context.Context, spec connectSpec) (*conn, error) {
	server := spec.server()
	if older.known(server) {
		c, err := open(ctx, spec, handshakeProtocol)
		if err != nil {
			older.forget(server)
		}
		return c, err
	}
	c, err := open(ctx, spec, "")
	switch {
	case err == nil:
		if !c.stateless() {
			older.remember(server)
		}
	case ctx.Err() != nil:
		// It may have waited for a handshake: the next connection opens with one.
		older.remember(server)
	case normTransport(spec.Transport) == "stdio" && !neverTaken(err) && !notStarted(err):
		// Some local servers stop on a first message that is not the handshake. A new process is started for it.
		c, err = open(ctx, spec, handshakeProtocol)
		if err == nil {
			older.remember(server)
		}
	}
	return c, err
}

// open connects with one revision, or with the newest both sides speak when it is empty.
func open(ctx context.Context, spec connectSpec, protocol string) (*conn, error) {
	tr, err := buildTransport(spec)
	if err != nil {
		return nil, err
	}
	followed := &followedCalls{}
	opts := &mcpsdk.ClientOptions{
		ProgressNotificationHandler: followed.announced,
		Capabilities: &mcpsdk.ClientCapabilities{Elicitation: &mcpsdk.ElicitationCapabilities{
			Form: &mcpsdk.FormElicitationCapabilities{}, URL: &mcpsdk.URLElicitationCapabilities{},
		}},
		MultiRoundTrip: &mcpsdk.MultiRoundTripOptions{Disabled: true},
	}
	if spec.screens {
		opts.Capabilities.AddExtension(screensExtension, map[string]any{"mimeTypes": []string{screenMIME}})
	}
	if spec.changed != nil {
		opts.ToolListChangedHandler = func(context.Context, *mcpsdk.ToolListChangedRequest) { spec.changed() }
	}
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: clientName, Version: clientVersion}, opts)
	client.AddSendingMiddleware(questionsOnlyWithoutSession)
	session, err := client.Connect(ctx, tr, &mcpsdk.ClientSessionOptions{ProtocolVersion: protocol})
	if err != nil {
		return nil, classify(err)
	}
	return &conn{session: session, followed: followed}, nil
}

func (c *conn) stateless() bool {
	res := c.session.InitializeResult()
	return res != nil && res.ProtocolVersion >= statelessProtocol
}

// ping asks the server whether it is there. The revisions without sessions have no ping: the server is asked what it
// can do instead.
func (c *conn) ping(ctx context.Context) error {
	if c.stateless() {
		_, err := c.session.Discover(ctx, nil)
		return classify(err)
	}
	return classify(c.session.Ping(ctx, nil))
}
