package service

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/tidert/tidert/runtime/internal/application/background/channelhost"
	cq "github.com/tidert/tidert/runtime/internal/application/background/channelqueue"
	"log/slog"
	"net/http"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/tidert/tidert/runtime/internal/application/background/runner"
	"github.com/tidert/tidert/runtime/internal/application/background/store"
	"github.com/tidert/tidert/runtime/internal/infrastructure/persistence/db"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

type Inbound interface {
	Start(ctx context.Context) error
	Handler() http.Handler
}

type Setup struct {
	Processor runner.Processor
	Inbound   Inbound
	Rearm     func(context.Context, CreateTriggerRequest) (store.Trigger, error)
	Disarm    func(context.Context, store.Trigger) (bool, error)
	Channels  Channels
}

// Channels serves the channel plugins; nil when they are off.
type Channels interface {
	Run(ctx context.Context)
	ServeWebhook(w http.ResponseWriter, r *http.Request, instance, path string)
	Refresh()
	// The operations on links are for the project that owns the instance.
	NewCode(ctx context.Context, project, instance, userID string, about []byte, lasts time.Duration) (string, error)
	SetLink(ctx context.Context, project, instance, sender, userID string, about []byte) (*cq.Link, error)
	Link(ctx context.Context, project, instance, sender string) (*cq.Link, error)
	Links(ctx context.Context, project, instance, userID, after string, limit int) ([]cq.Link, error)
	DeleteLink(ctx context.Context, project, instance, sender string) error
	Pause(ctx context.Context, project, instance, sender string, until time.Time) (*cq.Link, error)
	Resume(ctx context.Context, project, instance, sender string) (*cq.Link, error)
	Tell(ctx context.Context, project, instance, sender, userID string, t channelhost.Tell) (*channelhost.Told, error)
	Ask(ctx context.Context, project, instance, sender, userID string, t channelhost.AskedTurn) (string, error)
	Told(ctx context.Context, project, instance, id string) (*channelhost.Told, error)
	ForgetUser(ctx context.Context, project, userID string) error
	SetAccount(ctx context.Context, project, provider, name, user string, settings map[string]any) (*channelhost.AccountView, error)
	Account(ctx context.Context, project, provider, name string) (*channelhost.AccountView, error)
	Accounts(ctx context.Context, project, provider, user, after string, limit int) ([]channelhost.AccountView, error)
	RemoveAccount(ctx context.Context, project, provider, name string) error
	ConnectLink(ctx context.Context, project, provider, name, user, back string, lasts time.Duration) (string, error)
}

type Service struct {
	cfg     Config
	log     *slog.Logger
	store   *store.Store
	pool    *runner.Pool
	httpd   *http.Server
	closeDB func() error
	started time.Time
	inbound Inbound
	rearm   func(context.Context, CreateTriggerRequest) (store.Trigger, error)
	disarm  func(context.Context, store.Trigger) (bool, error)
	plugins Channels
}

func New(cfg Config, build func(*store.Store) (Setup, error), log *slog.Logger) (*Service, error) {
	if log == nil {
		log = slog.Default()
	}
	gdb, closeDB, err := openDB(cfg)
	if err != nil {
		return nil, err
	}
	st := store.New(gdb)
	if err := st.Migrate(); err != nil {
		_ = closeDB()
		return nil, fmt.Errorf("background: migrate: %w", err)
	}
	setup, err := build(st)
	if err != nil {
		_ = closeDB()
		return nil, fmt.Errorf("background: build: %w", err)
	}
	if setup.Processor == nil {
		_ = closeDB()
		return nil, fmt.Errorf("background: build returned a nil processor")
	}
	pool := runner.New(st, setup.Processor, runner.Options{
		Workers:  cfg.Workers,
		LeaseTTL: cfg.LeaseTTL,
		Logger:   log,
	})
	s := &Service{
		cfg:     cfg,
		log:     log,
		store:   st,
		pool:    pool,
		closeDB: closeDB,
		started: time.Now(),
		inbound: setup.Inbound,
		rearm:   setup.Rearm,
		disarm:  setup.Disarm,
		plugins: setup.Channels,
	}
	s.httpd = &http.Server{Addr: cfg.HTTPAddr, Handler: s.mux(), ReadHeaderTimeout: 5 * time.Second}
	return s, nil
}

func openDB(cfg Config) (*gorm.DB, func() error, error) {
	var dial gorm.Dialector
	switch cfg.DBDriver {
	case "sqlite", "":
		dial = sqlite.Open(db.SQLiteDSNWithPragmas(cfg.DBDSN))
	case "postgres":
		dial = postgres.Open(cfg.DBDSN)
	default:
		return nil, nil, fmt.Errorf("background: unknown DB driver %q (sqlite|postgres)", cfg.DBDriver)
	}
	gdb, err := gorm.Open(dial, &gorm.Config{
		Logger:  gormlogger.Default.LogMode(gormlogger.Warn),
		NowFunc: func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		return nil, nil, fmt.Errorf("background: open db: %w", err)
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, nil, err
	}
	if cfg.DBDriver == "sqlite" || cfg.DBDriver == "" {
		sqlDB.SetMaxOpenConns(1)
	}
	return gdb, sqlDB.Close, nil
}

func (s *Service) mux() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"status": "ok", "uptime_sec": int(time.Since(s.started).Seconds())})
	})
	m.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		counts, _ := s.store.Counts(r.Context())
		writeJSON(w, map[string]any{
			"pool":       s.pool.Stats(),
			"jobs":       counts,
			"uptime_sec": int(time.Since(s.started).Seconds()),
		})
	})

	if s.plugins != nil {
		s.channelRoutes(m)
	}
	m.Handle("/ops/", http.StripPrefix("/ops", opsRoutes(s.store, OpsConfig{Token: s.cfg.OpsToken, Rearm: s.rearm, Disarm: s.disarm})))

	if s.inbound != nil {
		if h := s.inbound.Handler(); h != nil {
			m.Handle("/", h)
		}
	}
	return m
}

func (s *Service) Run(ctx context.Context) error {
	go func() {
		defer safego.Recover("service.Run")
		if err := s.httpd.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			s.log.Error("background: http", "err", err.Error())
		}
	}()
	s.log.Info("background service up",
		"http", s.cfg.HTTPAddr, "workers", s.cfg.Workers, "driver", s.cfg.DBDriver)

	if s.inbound != nil {
		go func() {
			defer safego.Recover("service.Run")
			if err := s.inbound.Start(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("background: inbound", "err", err.Error())
			}
		}()
	}

	pluginsDone := make(chan struct{})
	safego.Go("service.channels", func() {
		defer close(pluginsDone)
		if s.plugins != nil {
			s.plugins.Run(ctx)
		}
	})

	s.pool.Run(ctx)
	<-pluginsDone

	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.httpd.Shutdown(sctx)
	s.log.Info("background service stopped")
	return s.closeDB()
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

const defaultAlertStreak = 3
