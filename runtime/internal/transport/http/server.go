package http

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	nethttp "net/http"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
)

type Options struct {
	Addr            string
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	HandlerTimeout  time.Duration
	ShutdownTimeout time.Duration
	CORSOrigins     []string
	// ProjectOrigin, when set, also admits the browser origins of published
	// projects (public_api). Origins CORSOrigins already admits are untouched;
	// project origins never get credentials (end users authenticate by token).
	ProjectOrigin func(origin string) bool
	// Middlewares are extra handlers wrapped around every route, applied after
	// the built-in chain (RealIP is already set, so an IP rate limiter here sees
	// the real client address) and before any route is mounted. Nil = none.
	Middlewares []func(nethttp.Handler) nethttp.Handler
}

type Server struct {
	srv    *nethttp.Server
	router *chi.Mux
	opts   Options
	logger *slog.Logger
}

func New(opts Options, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.ReadTimeout == 0 {
		opts.ReadTimeout = 30 * time.Second
	}

	if opts.ShutdownTimeout == 0 {
		opts.ShutdownTimeout = 30 * time.Second
	}

	if opts.HandlerTimeout == 0 {
		opts.HandlerTimeout = 10 * time.Minute
	}

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(proxiedClientIP)
	r.Use(middleware.Recoverer)
	r.Use(slogRequestLogger(logger))
	r.Use(middleware.Timeout(opts.HandlerTimeout))

	allowCreds := len(opts.CORSOrigins) > 0
	for _, o := range opts.CORSOrigins {
		if o == "*" {
			allowCreds = false
			break
		}
	}
	// Chrome's Private Network Access blocks a public HTTPS page (the OAuth
	// bounce on the account service) from fetching a private address like this
	// daemon's 127.0.0.1 port unless the preflight opts in here - go-chi/cors
	// (v1.2.1) predates PNA and never sets this header. Without it, the
	// bounce page's own-port discovery silently fails and "Configure"
	// never flips to "Connected" even after a real OAuth grant.
	r.Use(allowPrivateNetwork(opts.CORSOrigins, opts.ProjectOrigin))
	r.Use(crossOriginMutationGuard(opts.CORSOrigins, opts.ProjectOrigin))
	corsMethods := []string{"GET", "POST", "PUT", "DELETE", "PATCH", "OPTIONS"}
	corsExposed := []string{"Link", "X-Request-ID", "X-Trace-Id", "Idempotent-Replayed", "Retry-After", "RateLimit-Limit", "RateLimit-Remaining", "RateLimit-Reset"}
	staticCORS := cors.Handler(cors.Options{
		AllowedOrigins:   opts.CORSOrigins,
		AllowedMethods:   corsMethods,
		AllowedHeaders:   []string{"*"},
		ExposedHeaders:   corsExposed,
		AllowCredentials: allowCreds,
		MaxAge:           300,
	})
	if opts.ProjectOrigin == nil {
		r.Use(staticCORS)
	} else {
		projectCORS := cors.Handler(cors.Options{
			AllowOriginFunc:  func(_ *nethttp.Request, origin string) bool { return opts.ProjectOrigin(origin) },
			AllowedMethods:   corsMethods,
			AllowedHeaders:   []string{"*"},
			ExposedHeaders:   corsExposed,
			AllowCredentials: false,
			MaxAge:           300,
		})
		r.Use(projectCORSDispatch(opts.CORSOrigins, opts.ProjectOrigin, staticCORS, projectCORS))
	}

	// Caller-supplied middlewares (e.g. per-IP rate limit) — after RealIP so
	// they see the true client address, before routes are mounted.
	for _, mw := range opts.Middlewares {
		if mw != nil {
			r.Use(mw)
		}
	}

	srv := &nethttp.Server{
		Addr:              opts.Addr,
		Handler:           r,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       opts.ReadTimeout,
		WriteTimeout:      opts.WriteTimeout,
		IdleTimeout:       120 * time.Second,
	}

	s := &Server{srv: srv, router: r, opts: opts, logger: logger}
	s.registerSystemRoutes()
	return s
}

func isSameHostOrigin(r *nethttp.Request, origin string) bool {
	if r.Host == "" || origin == "" {
		return false
	}
	return strings.EqualFold(origin, "http://"+r.Host) || strings.EqualFold(origin, "https://"+r.Host)
}

func isBrowserOriginAllowed(r *nethttp.Request, origin string, corsOrigins []string, projectOrigin func(string) bool) bool {
	if origin == "" || strings.EqualFold(origin, "null") {
		return false
	}
	if isSameHostOrigin(r, origin) {
		return true
	}
	if len(corsOrigins) > 0 && staticOriginAllowed(corsOrigins, origin) {
		return true
	}
	if projectOrigin != nil && projectOrigin(origin) {
		return true
	}
	return false
}

func allowPrivateNetwork(corsOrigins []string, projectOrigin func(string) bool) func(nethttp.Handler) nethttp.Handler {
	return func(next nethttp.Handler) nethttp.Handler {
		return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
			if r.Header.Get("Access-Control-Request-Private-Network") == "true" {
				if isBrowserOriginAllowed(r, r.Header.Get("Origin"), corsOrigins, projectOrigin) {
					w.Header().Set("Access-Control-Allow-Private-Network", "true")
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

func crossOriginMutationGuard(corsOrigins []string, projectOrigin func(string) bool) func(nethttp.Handler) nethttp.Handler {
	return func(next nethttp.Handler) nethttp.Handler {
		return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
			switch r.Method {
			case nethttp.MethodGet, nethttp.MethodHead, nethttp.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			if strings.HasPrefix(r.URL.Path, "/api/public/") {
				next.ServeHTTP(w, r)
				return
			}
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			secSite := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
			if origin == "" && secSite != "cross-site" {
				next.ServeHTTP(w, r)
				return
			}
			if isBrowserOriginAllowed(r, origin, corsOrigins, projectOrigin) {
				next.ServeHTTP(w, r)
				return
			}
			writeJSON(w, nethttp.StatusForbidden, map[string]string{
				"error":   "cross_origin_forbidden",
				"message": "cross-origin browser requests are not permitted from this origin",
			})
		})
	}
}

func (s *Server) Router() chi.Router { return s.router }

func (s *Server) HTTPServer() *nethttp.Server { return s.srv }

func (s *Server) Start() error {
	addr := s.srv.Addr
	if addr == "" {
		addr = ":http"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		if errors.Is(err, syscall.EADDRINUSE) {
			return fmt.Errorf("http: %s is already in use by another program: stop it, or start on another port with server.port (TIDE_SERVER__PORT=8100) and point the CLI at it with TIDE_URL", addr)
		}
		return fmt.Errorf("http: listen: %w", err)
	}
	s.logger.Info("http: listening", slog.String("addr", ln.Addr().String()))
	if err := s.srv.Serve(ln); err != nil && !errors.Is(err, nethttp.ErrServerClosed) {
		return fmt.Errorf("http: serve: %w", err)
	}
	return nil
}

func (s *Server) Shutdown(ctx context.Context) error {
	shutdownCtx, cancel := context.WithTimeout(ctx, s.opts.ShutdownTimeout)
	defer cancel()
	if err := s.srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("http: shutdown: %w", err)
	}
	return nil
}

func (s *Server) registerSystemRoutes() {
	s.router.Get("/healthz", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		writeJSON(w, nethttp.StatusOK, map[string]string{"status": "ok"})
	})
	s.router.Get("/readyz", func(w nethttp.ResponseWriter, r *nethttp.Request) {
		writeJSON(w, nethttp.StatusOK, map[string]string{"status": "ready"})
	})
}

func writeJSON(w nethttp.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func slogRequestLogger(logger *slog.Logger) func(nethttp.Handler) nethttp.Handler {
	return func(next nethttp.Handler) nethttp.Handler {
		return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
			start := time.Now()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)
			logger.Info("http",
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Int("status", ww.Status()),
				slog.Int("bytes", ww.BytesWritten()),
				slog.Duration("duration", time.Since(start)),
				slog.String("request_id", middleware.GetReqID(r.Context())),
			)
		})
	}
}
