package channel

import (
	"context"
	"encoding/json"
	"io"
	"os"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

// Plugin is what every channel implements. The optional interfaces below add to it.
type Plugin interface {
	// Info names the plugin and says what it can do.
	Info() Info
	// Open prepares one instance. A wrong configuration is an *Error with CodeConfig, in words a person can act on.
	Open(ctx context.Context, instance Instance, host Host) error
	Close(ctx context.Context, instanceID string) error
	Send(ctx context.Context, params SendParams) (SendResult, error)
}

type Info struct {
	Name         string
	Version      string
	Capabilities Capabilities
}

// Webhooker reads the platform's posts. It checks the platform's signature before it returns an event.
type Webhooker interface {
	Webhook(ctx context.Context, req WebhookRequest) (WebhookResponse, error)
}

type Typer interface {
	Typing(ctx context.Context, params TypingParams) error
}

// MediaFetcher writes a received file to params.Path.
type MediaFetcher interface {
	FetchMedia(ctx context.Context, params MediaFetchParams) (Media, error)
}

// Connector lets a person connect their account by signing in with the platform, instead of typing its settings.
type Connector interface {
	Connect(ctx context.Context, params ConnectParams) (ConnectResult, error)
}

type HealthChecker interface {
	Health(ctx context.Context, instanceID string) error
}

// Host is what a plugin may ask of the runtime. A plugin keeps no state of its own: it stores it here.
type Host interface {
	// Events hands over what was read by polling or a socket. It returns once they are stored:
	// only then may the plugin move its offset.
	Events(ctx context.Context, instanceID string, events []Event) error
	State(ctx context.Context, instanceID, key string) (json.RawMessage, error)
	SetState(ctx context.Context, instanceID, key string, value json.RawMessage) error
}

// Serve runs a plugin on stdin and stdout until the host closes them or asks it to shut down.
func Serve(ctx context.Context, p Plugin) error {
	out := os.Stdout
	// The protocol owns stdout: anything else a plugin prints goes to the logs.
	os.Stdout = os.Stderr
	defer func() { os.Stdout = out }()
	return ServeOn(ctx, p, os.Stdin, out)
}

// ServeOn is Serve on any pair of streams.
func ServeOn(ctx context.Context, p Plugin, r io.Reader, w io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &server{plugin: p, shutdown: cancel, ready: make(chan struct{})}
	conn := NewConn(ctx, r, w, s.handle)
	s.conn = conn
	close(s.ready)
	select {
	case <-conn.Done():
	case <-ctx.Done():
	}
	return nil
}

type server struct {
	plugin   Plugin
	conn     *Conn
	shutdown context.CancelFunc
	ready    chan struct{}
}

func (s *server) Events(ctx context.Context, instanceID string, events []Event) error {
	return s.conn.Call(ctx, MethodEvents, EventsParams{Instance: instanceID, Events: events}, nil)
}

func (s *server) State(ctx context.Context, instanceID, key string) (json.RawMessage, error) {
	var out StateResult
	err := s.conn.Call(ctx, MethodStateGet, StateParams{Instance: instanceID, Key: key}, &out)
	return out.Value, err
}

func (s *server) SetState(ctx context.Context, instanceID, key string, value json.RawMessage) error {
	return s.conn.Call(ctx, MethodStateSet, StateParams{Instance: instanceID, Key: key, Value: value}, nil)
}

func (s *server) handle(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	<-s.ready
	switch method {
	case MethodInitialize:
		return call(raw, func(in InitializeParams) (InitializeResult, error) {
			version, err := Negotiate(in.Protocols, Protocol)
			if err != nil {
				return InitializeResult{}, Errorf(CodeUnsupported, "%s", err)
			}
			info := s.plugin.Info()
			return InitializeResult{Name: info.Name, Version: info.Version, Protocol: version, Capabilities: info.Capabilities}, nil
		})
	case MethodInstanceOpen:
		return call(raw, func(in Instance) (struct{}, error) { return struct{}{}, s.plugin.Open(ctx, in, s) })
	case MethodInstanceClose:
		return call(raw, func(in InstanceRef) (struct{}, error) { return struct{}{}, s.plugin.Close(ctx, in.Instance) })
	case MethodSend:
		return call(raw, func(in SendParams) (SendResult, error) { return s.plugin.Send(ctx, in) })
	case MethodWebhook:
		if h, ok := s.plugin.(Webhooker); ok {
			return call(raw, func(in WebhookRequest) (WebhookResponse, error) { return h.Webhook(ctx, in) })
		}
	case MethodTyping:
		if t, ok := s.plugin.(Typer); ok {
			return call(raw, func(in TypingParams) (struct{}, error) { return struct{}{}, t.Typing(ctx, in) })
		}
	case MethodMediaFetch:
		if f, ok := s.plugin.(MediaFetcher); ok {
			return call(raw, func(in MediaFetchParams) (Media, error) { return f.FetchMedia(ctx, in) })
		}
	case MethodConnect:
		if c, ok := s.plugin.(Connector); ok {
			return call(raw, func(in ConnectParams) (ConnectResult, error) { return c.Connect(ctx, in) })
		}
	case MethodHealth:
		if h, ok := s.plugin.(HealthChecker); ok {
			return call(raw, func(in InstanceRef) (struct{}, error) { return struct{}{}, h.Health(ctx, in.Instance) })
		}
		return struct{}{}, nil
	case MethodShutdown:
		// Answer first, then leave.
		defer safego.Go("channel.shutdown", s.shutdown)
		return struct{}{}, nil
	}
	return nil, Errorf(CodeMethodNotFound, "unknown method %q", method)
}

func call[In, Out any](raw json.RawMessage, f func(In) (Out, error)) (any, error) {
	var in In
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, Errorf(CodeInvalidParams, "the parameters cannot be read: %v", err)
		}
	}
	return f(in)
}
