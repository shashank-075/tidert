package worker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"github.com/tidert/tidert/runtime/internal/platform/procattr"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type supervisor struct {
	id      string
	spec    Spec
	envSec  string
	logger  *slog.Logger
	onReady func(addr string)

	status   atomic.Int32
	restarts atomic.Int32
	address  atomic.Pointer[string]
	pid      atomic.Int32
	startAt  atomic.Pointer[time.Time]

	cmdMu      sync.Mutex
	cmd        *exec.Cmd
	stdoutRing *ringBuffer
	stderrRing *ringBuffer

	stopCh  chan struct{}
	doneCh  chan struct{}
	started atomic.Bool
}

func newSupervisor(id string, spec Spec, logger *slog.Logger) *supervisor {
	if logger == nil {
		logger = slog.Default()
	}
	return &supervisor{
		id:         id,
		spec:       spec,
		envSec:     generateSecret(),
		logger:     logger,
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
		stdoutRing: newRingBuffer(spec.StdoutRing),
		stderrRing: newRingBuffer(spec.StdoutRing),
	}
}

func (s *supervisor) Start(ctx context.Context) error {
	if !s.started.CompareAndSwap(false, true) {
		return nil
	}
	s.status.Store(int32(StatusStarting))
	safego.Go("worker.runLoop", func() { s.runLoop(ctx) })
	return s.waitReady(ctx)
}

func (s *supervisor) waitReady(ctx context.Context) error {
	d := s.spec.StartTimeout
	deadline := time.Now().Add(d)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if a := s.address.Load(); a != nil && *a != "" {
			s.status.Store(int32(StatusReady))
			return nil
		}
		if s.status.Load() == int32(StatusFailed) {
			return ErrSpawnFailed
		}
		if time.Now().After(deadline) {
			s.logger.Error("worker: startup timeout",
				slog.String("id", s.id),
				slog.String("stdout", s.stdoutRing.snapshot()),
				slog.String("stderr", s.stderrRing.snapshot()))
			return ErrStartupTimeout
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return ctx.Err()
		case <-s.stopCh:
			return ErrManagerStopped
		}
	}
}

func (s *supervisor) runLoop(parentCtx context.Context) {
	defer close(s.doneCh)

	backoff := s.spec.BackoffMin
	consecutiveFails := 0

	for {
		select {
		case <-s.stopCh:
			return
		case <-parentCtx.Done():
			return
		default:
		}

		err := s.spawnAndWait(parentCtx)
		select {
		case <-s.stopCh:
			s.status.Store(int32(StatusStopped))
			return
		default:
		}
		if errors.Is(err, context.Canceled) {
			s.status.Store(int32(StatusStopped))
			return
		}
		errStr := "clean exit"
		if err != nil {
			errStr = err.Error()
		}
		s.logger.Warn("worker: instance exited, will restart",
			slog.String("id", s.id),
			slog.String("err", errStr),
			slog.Int("backoff_ms", int(backoff/time.Millisecond)))
		consecutiveFails++
		s.restarts.Add(1)
		if s.spec.MaxFailures > 0 && consecutiveFails >= s.spec.MaxFailures {
			s.status.Store(int32(StatusFailed))
			s.logger.Error("worker: max failures exceeded, giving up",
				slog.String("id", s.id),
				slog.Int("failures", consecutiveFails))
			return
		}

		select {
		case <-time.After(backoff):
		case <-s.stopCh:
			return
		case <-parentCtx.Done():
			return
		}
		backoff *= 2
		if backoff > s.spec.BackoffMax {
			backoff = s.spec.BackoffMax
		}

		if s.runDuration() > 30*time.Second {
			consecutiveFails = 0
			backoff = s.spec.BackoffMin
		}

		empty := ""
		s.address.Store(&empty)
	}
}

func (s *supervisor) spawnAndWait(ctx context.Context) error {
	cmd := exec.Command(s.spec.Binary, s.spec.Args...)
	cmd.Env = s.buildEnv()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("stderr pipe: %w", err)
	}
	configureProcAttr(cmd)
	procattr.DieWithParent(cmd)

	s.cmdMu.Lock()
	s.cmd = cmd
	s.cmdMu.Unlock()

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	trackChild(cmd)
	s.pid.Store(int32(cmd.Process.Pid))
	now := time.Now()
	s.startAt.Store(&now)
	s.status.Store(int32(StatusRunning))

	safego.Go("worker.pumpLines", func() { s.pumpLines(stdout, s.stdoutRing, true) })
	safego.Go("worker.pumpLines", func() { s.pumpLines(stderr, s.stderrRing, false) })

	exitErr := cmd.Wait()
	if exitErr == nil {
		return nil
	}
	return exitErr
}

func (s *supervisor) pumpLines(r io.Reader, ring *ringBuffer, isStdout bool) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 4096), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		ring.append(line)
		if isStdout && strings.HasPrefix(line, readyLinePrefix) {
			addr := strings.TrimPrefix(line, readyLinePrefix)
			addr = strings.TrimSpace(addr)
			s.address.Store(&addr)
			if s.onReady != nil {
				s.onReady(addr)
			}
		}
	}
}

var workerBlockedEnvPrefixes = []string{
	"TIDE_SECRET_KEY", "TIDE_MASTER_KEY", "TIDE_SERVER_KEY",
	"TIDE_BG_OPS_TOKEN", "TIDE_BG_SERVICE_JWT", "TIDE_CONNECTORS_SECRET",
	"TIDE_GATEWAY_MASTER_KEY", "TIDE_GATEWAY_ADMIN_KEY",
	"STRIPE_", "META_APP_SECRET", "GOOGLE_CLIENT_SECRET", "GITHUB_CLIENT_SECRET",
}

func workerEnvAllowed(key string) bool {
	u := strings.ToUpper(strings.TrimSpace(key))
	for _, p := range workerBlockedEnvPrefixes {
		if u == p || strings.HasPrefix(u, p) {
			return false
		}
	}
	return true
}

func (s *supervisor) buildEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if ok && workerEnvAllowed(k) {
			env = append(env, kv)
		}
	}
	env = append(env,
		EnvSecretKey+"="+s.envSec,
		"TIDE_WORKER_KIND="+string(s.spec.Kind),
		"TIDE_WORKER_ID="+s.id,
	)
	for k, v := range s.spec.Env {
		env = append(env, k+"="+v)
	}
	return env
}

func (s *supervisor) runDuration() time.Duration {
	t := s.startAt.Load()
	if t == nil {
		return 0
	}
	return time.Since(*t)
}

func (s *supervisor) Stop(ctx context.Context) error {
	if !s.started.Load() {
		return nil
	}
	s.status.Store(int32(StatusDraining))
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
	s.cmdMu.Lock()
	cmd := s.cmd
	s.cmdMu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = sendStopSignal(cmd.Process)
		go func() {
			defer safego.Recover("worker.Stop")
			deadline := time.Now().Add(s.spec.StopTimeout)
			tick := time.NewTicker(50 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-s.doneCh:
					return
				case <-tick.C:
					if time.Now().After(deadline) {
						s.logger.Warn("worker: hard kill after stop timeout",
							slog.String("id", s.id))
						_ = hardKill(cmd.Process)
						return
					}
				}
			}
		}()
	}
	select {
	case <-s.doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *supervisor) snapshot() Handle {
	addr := ""
	if a := s.address.Load(); a != nil {
		addr = *a
	}
	startAt := time.Time{}
	if t := s.startAt.Load(); t != nil {
		startAt = *t
	}
	return Handle{
		ID:       s.id,
		Kind:     s.spec.Kind,
		PID:      int(s.pid.Load()),
		Address:  addr,
		Status:   Status(s.status.Load()),
		Restarts: int(s.restarts.Load()),
		StartAt:  startAt,
	}
}

func (s *supervisor) Stdout() string { return s.stdoutRing.snapshot() }
func (s *supervisor) Stderr() string { return s.stderrRing.snapshot() }
