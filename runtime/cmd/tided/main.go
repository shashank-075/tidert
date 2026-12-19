package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/tidert/tidert/harness/hostwire"

	"github.com/kardianos/service"

	"github.com/tidert/tidert/runtime/internal/platform/singleton"
	"go.uber.org/automaxprocs/maxprocs"

	"github.com/tidert/tidert/runtime/internal/platform/config"
	"github.com/tidert/tidert/runtime/internal/platform/memwatch"
	"github.com/tidert/tidert/runtime/internal/platform/pathutil"
	"github.com/tidert/tidert/runtime/internal/platform/version"
	"github.com/tidert/tidert/runtime/internal/transport/server"

	_ "github.com/tidert/tidert/runtime/internal/infrastructure/connector"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/appdb"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/bash"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/browser"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/catalog"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/database"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/decide"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/filesystem"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/http"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/imagetool"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/lsp"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/mcp"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/rag"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/scheduler"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/web"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/whatsapp"
	_ "github.com/tidert/tidert/runtime/internal/infrastructure/modules/workspace"
)

type program struct {
	cfgPath  string
	logger   service.Logger
	cancel   context.CancelFunc
	done     chan struct{}
	lock     *singleton.Lock
	stateDir string
}

// stateDir is what two daemons would fight over: the SQLite file, the installed
// apps and the sessions all live under it. Locking that rather than "the
// machine" forbids the harmful case and still lets a daemon on a separate data
// directory run alongside.
func stateDir(cfg *config.Config) string {
	if cfg.Database.Driver == "sqlite" && cfg.Database.DSN != "" {
		if dir := filepath.Dir(cfg.Database.DSN); dir != "" && dir != "." {
			return dir
		}
	}
	if cfg.Apps.Root != "" {
		return cfg.Apps.Root
	}
	return "."
}

func (p *program) Start(service.Service) error {
	cfg, err := config.Load(p.cfgPath)
	if err != nil {
		return fmt.Errorf("config load: %w", err)
	}
	memwatch.TuneRuntime(cfg.IsLocal(), nil)
	// Refuse to be the second daemon on this data directory. Two of them share
	// one database and one apps tree, so the newcomer quietly corrupts the
	// state of the one already serving.
	dir := stateDir(cfg)
	lock, err := singleton.Acquire(dir)
	if err != nil {
		return err
	}
	p.lock = lock
	p.stateDir = dir
	if err := singleton.WritePortFile(dir, cfg.Server.Port); err != nil {
		_ = p.logger.Warningf("port file: %v", err)
	}
	d, err := server.Build(cfg, hostwire.Build)
	if err != nil {
		return fmt.Errorf("server build: %w", err)
	}
	d.SetConfigPath(p.cfgPath)

	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	p.done = make(chan struct{})
	home, _ := os.UserHomeDir()
	memwatch.Start(ctx, memwatch.FromEnv(filepath.Join(home, ".tide")), nil)

	go func() {
		defer close(p.done)
		if err := d.Start(ctx); err != nil && ctx.Err() == nil {
			_ = p.logger.Errorf("daemon stopped with error: %v", err)
			// Leave, so that the service manager sees the failure and restarts.
			fmt.Fprintln(os.Stderr, "tided:", err)
			os.Exit(1)
		}
	}()
	return nil
}

func (p *program) Stop(service.Service) error {
	if p.cancel != nil {
		p.cancel()
	}
	if p.done != nil {
		<-p.done
	}
	p.lock.Release()
	if p.stateDir != "" {
		singleton.RemovePortFile(p.stateDir)
	}
	return nil
}

func main() {
	_, _ = maxprocs.Set()
	pathutil.AugmentPath()

	configPath := flag.String("config", "config.yaml", "Path to YAML config file")
	// Only meaningful next to `install`: a Windows service runs as LocalSystem,
	// whose home is not the user's, so the installer has to name the profile it
	// installed for. Recorded in the service's environment and honoured on every
	// later start.
	dataDir := flag.String("data", "", "Data directory to serve (defaults to ~/.tide)")
	showVersion := flag.Bool("version", false, "Print version and exit")
	flag.Usage = usage
	flag.Parse()
	if *showVersion {
		fmt.Println("tided " + version.String())
		return
	}
	action := flag.Arg(0)

	absConfig, err := filepath.Abs(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve config path: %v\n", err)
		os.Exit(1)
	}

	if action == "key" {
		runKeyCommand(absConfig, flag.Args()[1:])
	}
	if action == "lint" {
		runLintCommand(absConfig, flag.Args()[1:])
	}
	if action == "replay" {
		os.Exit(runReplay(flag.Args()[1:], os.Stdout, os.Stderr))
	}
	if action == "eval" {
		os.Exit(runEval(flag.Args()[1:], os.Stdout, os.Stderr))
	}
	if action == "eval-runner" {
		os.Exit(runEvalRunner(flag.Args()[1:], os.Stdout, os.Stderr))
	}

	svcConfig := &service.Config{
		Name:             "tided",
		DisplayName:      "TideRT Daemon",
		Description:      "TideRT declarative AI agent daemon.",
		Arguments:        []string{"-config", absConfig, "run"},
		WorkingDirectory: filepath.Dir(absConfig),
		Option: service.KeyValue{
			"Restart":     "on-failure",
			"OnFailure":   "restart",
			"RunAtLoad":   true,
			"LimitNOFILE": 1048576,
			// A desktop daemon belongs to the person using the machine, not to
			// the machine. systemd and launchd both take a per-user unit, so an
			// unprivileged install registers one and needs no elevation at all;
			// run as root and you get the system service instead. Windows has no
			// per-user services, which is why its installer asks to elevate.
			"UserService": os.Geteuid() != 0,
		},
	}

	prg := &program{cfgPath: absConfig}
	s, err := service.New(prg, svcConfig)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service init: %v\n", err)
		os.Exit(1)
	}

	prg.logger, err = s.Logger(nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "service logger: %v\n", err)
		os.Exit(1)
	}

	if *dataDir != "" {
		_ = os.Setenv(config.DataDirEnv, *dataDir)
		svcConfig.EnvVars = map[string]string{config.DataDirEnv: *dataDir}
	}

	switch action {
	case "", "run":
		if err := s.Run(); err != nil {
			_ = prg.logger.Error(err)
			os.Exit(1)
		}
	case "status":
		st, err := s.Status()
		if err != nil {
			fmt.Fprintf(os.Stderr, "status: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("tided: %s\n", statusText(st))
	case "install", "uninstall", "start", "stop", "restart":
		if err := service.Control(s, action); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", action, err)
			os.Exit(1)
		}
		fmt.Printf("tided: %s ok\n", action)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (install|uninstall|start|stop|restart|status|run|key|lint|replay|eval|eval-runner)\n", action)
		os.Exit(2)
	}
}

func statusText(st service.Status) string {
	switch st {
	case service.StatusRunning:
		return "running"
	case service.StatusStopped:
		return "stopped"
	default:
		return "unknown (not installed?)"
	}
}

const usageText = `tided runs the TideRT runtime.

usage: tided [-config FILE] [-data DIR] <command> [args]

commands:
  run                 run the runtime in the foreground (the default)
  install             register the runtime as a service of this machine
  uninstall           remove the service
  start | stop | restart | status
                      control the service
  key create          create an API key for the public API
  lint PATH           check an app folder or app.yaml without installing it
  replay              replay a recorded conversation on a running runtime
  eval                replay a gateway dataset and score the replies
  eval-runner         claim replays queued in the gateway's dashboard and run them

flags:
  -config FILE        runtime config file (default config.yaml)
  -data DIR           data directory (default ~/.tide)
  -version            print the version and exit

Each command takes -h for its own flags.
`

func usage() {
	fmt.Fprint(flag.CommandLine.Output(), usageText)
}
