package socketio

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	socket "github.com/zishang520/socket.io/servers/socket/v3"
	siotypes "github.com/zishang520/socket.io/v3/pkg/types"

	"github.com/tidert/tidert/runtime/internal/domain/ports"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

type Options struct {
	Path              string
	Namespace         string
	PingInterval      time.Duration
	PingTimeout       time.Duration
	ConnectTimeout    time.Duration
	MaxHTTPBufferSize int64
	AllowedOrigins    []string
	// ExtraOrigin admits origins outside AllowedOrigins (the sites of
	// published projects), checked per request. Nil = the static list only.
	ExtraOrigin              func(origin string) bool
	RedisURL                 string
	MaxDisconnectionDuration time.Duration
}

func DefaultOptions() Options {
	return Options{
		Path:                     "/socket.io/",
		PingInterval:             25 * time.Second,
		PingTimeout:              20 * time.Second,
		ConnectTimeout:           45 * time.Second,
		MaxHTTPBufferSize:        1_000_000,
		MaxDisconnectionDuration: 2 * time.Minute,
	}
}

type Server struct {
	clients  atomic.Int64
	lastLeft atomic.Int64
	// shared: events also reach the clients of other nodes.
	shared   bool
	recovery time.Duration

	io        *socket.Server
	logger    *slog.Logger
	defaultNS string

	mu              sync.RWMutex
	authHandler     ports.AuthHandler
	connHandlers    []ports.ConnectionHandler
	disconnHandlers []ports.DisconnectHandler
	eventHandlers   map[string][]ports.EventHandler
}

func New(opts Options, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.Path == "" {
		opts.Path = "/socket.io/"
	}

	so := socket.DefaultServerOptions()
	so.SetPath(opts.Path)
	if opts.ConnectTimeout > 0 {
		so.SetConnectTimeout(opts.ConnectTimeout)
	}
	if opts.PingInterval > 0 {
		so.SetPingInterval(opts.PingInterval)
	}
	if opts.PingTimeout > 0 {
		so.SetPingTimeout(opts.PingTimeout)
	}
	if opts.MaxHTTPBufferSize > 0 {
		so.SetMaxHttpBufferSize(opts.MaxHTTPBufferSize)
	}
	if len(opts.AllowedOrigins) > 0 {
		so.SetCors(corsFromOrigins(opts.AllowedOrigins, opts.ExtraOrigin))
	}
	if opts.MaxDisconnectionDuration > 0 {
		recovery := socket.DefaultConnectionStateRecovery()
		recovery.SetMaxDisconnectionDuration(int64(opts.MaxDisconnectionDuration / time.Millisecond))
		recovery.SetSkipMiddlewares(false)
		so.SetConnectionStateRecovery(recovery)
	}

	io := socket.NewServer(nil, so)

	ns := opts.Namespace
	if ns == "" {
		ns = "/"
	}

	s := &Server{
		io:            io,
		logger:        logger,
		defaultNS:     ns,
		eventHandlers: make(map[string][]ports.EventHandler),
		shared:        opts.RedisURL != "",
		recovery:      opts.MaxDisconnectionDuration,
	}
	s.installRootHandlers()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.io.ServeHandler(nil)
}

func (s *Server) IO() *socket.Server { return s.io }

func (s *Server) SetAuthHandler(h ports.AuthHandler) {
	s.mu.Lock()
	s.authHandler = h
	s.mu.Unlock()

	s.namespace(s.defaultNS).Use(func(client *socket.Socket, next func(*socket.ExtendedError)) {
		defer func() {
			if r := recover(); r != nil {
				s.logger.Error("socketio: auth handler panic",
					slog.Any("panic", r),
					slog.String("stack", string(debug.Stack())),
				)
				next(socket.NewExtendedError("internal error", nil))
			}
		}()

		s.mu.RLock()
		ah := s.authHandler
		s.mu.RUnlock()
		if ah == nil {
			next(nil)
			return
		}

		hs := client.Handshake()
		var token string
		var metadata map[string]any
		if hs != nil && hs.Auth != nil {
			metadata = hs.Auth
			if t, ok := hs.Auth["token"].(string); ok {
				token = t
			}
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := ah(ctx, token, metadata); err != nil {
			s.logger.Info("socketio: auth rejected",
				slog.String("client_id", string(client.Id())),
				slog.String("err", err.Error()),
			)
			next(socket.NewExtendedError(err.Error(), nil))
			return
		}
		next(nil)
	})
}

func (s *Server) OnConnection(h ports.ConnectionHandler) {
	s.mu.Lock()
	s.connHandlers = append(s.connHandlers, h)
	s.mu.Unlock()
}

func (s *Server) OnDisconnection(h ports.DisconnectHandler) {
	s.mu.Lock()
	s.disconnHandlers = append(s.disconnHandlers, h)
	s.mu.Unlock()
}

func (s *Server) OnEvent(event string, h ports.EventHandler) {
	s.mu.Lock()
	s.eventHandlers[event] = append(s.eventHandlers[event], h)
	s.mu.Unlock()
}

// nobodyListens says that no client is connected here, none left recently
// enough to come back for what it missed, and no other node is reached through
// this one: an event would be built, kept for recovery and read by no one.
func (s *Server) nobodyListens() bool {
	if s.shared || s.clients.Load() > 0 {
		return false
	}
	left := s.lastLeft.Load()
	return left == 0 || time.Since(time.Unix(0, left)) > s.recovery+time.Second
}

func (s *Server) Emit(ctx context.Context, namespace, room, event string, data any) error {
	if namespace == "" {
		namespace = s.defaultNS
	}
	if s.nobodyListens() {
		return nil
	}
	ns := s.namespace(namespace)
	if room != "" {
		return ns.To(socket.Room(room)).Emit(event, data)
	}
	return ns.Emit(event, data)
}

func (s *Server) Broadcast(ctx context.Context, namespace, event string, data any) error {
	if namespace == "" {
		namespace = s.defaultNS
	}
	return s.namespace(namespace).Emit(event, data)
}

func (s *Server) Close(ctx context.Context) error {
	done := make(chan error, 1)
	go func() {
		defer safego.Recover("socketio.Close")
		s.io.DisconnectSockets(true)
		done <- nil
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return fmt.Errorf("socketio: close timeout: %w", ctx.Err())
	}
}

func (s *Server) namespace(name string) socket.Namespace {
	if name == "" || name == "/" {
		return s.io.Sockets()
	}
	return s.io.Of(name, nil)
}

func (s *Server) installRootHandlers() {
	s.namespace(s.defaultNS).On("connection", func(clients ...any) {
		if len(clients) == 0 {
			return
		}
		raw, ok := clients[0].(*socket.Socket)
		if !ok {
			s.logger.Error("socketio: unexpected connection payload type")
			return
		}
		c := newClient(raw, s.logger)
		s.clients.Add(1)
		raw.On("disconnect", func(...any) {
			s.lastLeft.Store(time.Now().UnixNano())
			s.clients.Add(-1)
		})

		s.mu.RLock()
		eventHandlers := make(map[string][]ports.EventHandler, len(s.eventHandlers))
		for k, v := range s.eventHandlers {
			eventHandlers[k] = append([]ports.EventHandler(nil), v...)
		}
		connHandlers := append([]ports.ConnectionHandler(nil), s.connHandlers...)
		s.mu.RUnlock()

		for event, handlers := range eventHandlers {
			event, handlers := event, handlers
			raw.On(event, func(args ...any) {
				var data any
				if len(args) == 1 {
					data = args[0]
				} else if len(args) > 1 {
					data = args
				}
				go func() {
					defer func() {
						if r := recover(); r != nil {
							s.logger.Error("socketio: event handler panic",
								slog.String("event", event),
								slog.String("client_id", string(raw.Id())),
								slog.Any("panic", r),
								slog.String("stack", string(debug.Stack())),
							)
						}
					}()
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					for _, h := range handlers {
						if err := h(ctx, c, data); err != nil {
							s.logger.Warn("socketio: event handler error",
								slog.String("event", event),
								slog.String("err", err.Error()),
							)
						}
					}
				}()
			})
		}

		raw.On("disconnect", func(args ...any) {
			reason := "unknown"
			if len(args) > 0 {
				if r, ok := args[0].(string); ok {
					reason = r
				}
			}
			s.logger.Info("socketio: client disconnected",
				slog.String("client_id", string(raw.Id())),
				slog.String("reason", reason),
			)
			s.mu.RLock()
			handlers := append([]ports.DisconnectHandler(nil), s.disconnHandlers...)
			s.mu.RUnlock()
			id := string(raw.Id())
			for _, h := range handlers {
				func() {
					defer func() {
						if r := recover(); r != nil {
							s.logger.Error("socketio: disconnect handler panic",
								slog.String("client_id", id), slog.Any("panic", r))
						}
					}()
					h(id)
				}()
			}
		})

		go func() {
			defer func() {
				if r := recover(); r != nil {
					s.logger.Error("socketio: connection handler panic",
						slog.String("client_id", string(raw.Id())),
						slog.Any("panic", r),
						slog.String("stack", string(debug.Stack())),
					)
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			for _, h := range connHandlers {
				if err := h(ctx, c); err != nil {
					s.logger.Warn("socketio: connection handler error",
						slog.String("client_id", string(raw.Id())),
						slog.String("err", err.Error()),
					)
				}
			}
		}()

		s.logger.Info("socketio: client connected",
			slog.String("client_id", string(raw.Id())),
		)
	})
}

func corsFromOrigins(origins []string, extra func(string) bool) *siotypes.Cors {
	for _, o := range origins {
		if o == "*" {
			return &siotypes.Cors{Origin: "*", Credentials: false}
		}
	}
	if extra == nil {
		return &siotypes.Cors{Origin: origins, Credentials: true}
	}
	allowed := func(origin string) bool {
		for _, o := range origins {
			if strings.EqualFold(origin, o) {
				return true
			}
		}
		return extra(origin)
	}
	return &siotypes.Cors{Origin: allowed, Credentials: false}
}

var _ ports.RealtimeServer = (*Server)(nil)
