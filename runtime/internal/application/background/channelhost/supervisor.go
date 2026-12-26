// Package channelhost runs channel plugins for tide-background (RFC 0004).
package channelhost

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// openAtOnce is how many instances open at the same time.
const openAtOnce = 32

type Options struct {
	StartTimeout time.Duration
	MinBackoff   time.Duration
	MaxBackoff   time.Duration
	Log          *slog.Logger
}

func (o Options) withDefaults() Options {
	if o.StartTimeout <= 0 {
		o.StartTimeout = 30 * time.Second
	}
	if o.MinBackoff <= 0 {
		o.MinBackoff = time.Second
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = time.Minute
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return o
}

// Supervisor keeps one plugin process for all the instances of a channel, and restarts it with its instances.
type Supervisor struct {
	manifest channel.Manifest
	host     channel.HostFunc
	opt      Options

	mu        sync.Mutex
	proc      *channel.Process
	instances map[string]channel.Instance
	started   time.Time
	failures  int
	notBefore time.Time
	stopped   bool
}

func NewSupervisor(m channel.Manifest, host channel.HostFunc, opt Options) *Supervisor {
	return &Supervisor{manifest: m, host: host, opt: opt.withDefaults(), instances: map[string]channel.Instance{}}
}

// Open configures an instance. One that fails for a passing reason stays registered and is opened again.
func (s *Supervisor) Open(ctx context.Context, in channel.Instance) error {
	s.mu.Lock()
	proc, err := s.running(ctx)
	again := in
	again.New = false
	if err == nil || channel.IsRetryable(err) {
		s.instances[in.ID] = again
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	// Out of the lock: an account whose platform is slow holds back no other.
	if err = proc.Call(ctx, channel.MethodInstanceOpen, in, nil); err != nil && !channel.IsRetryable(err) {
		s.mu.Lock()
		delete(s.instances, in.ID)
		s.mu.Unlock()
	}
	return err
}

func (s *Supervisor) CloseInstance(ctx context.Context, id string) error {
	s.mu.Lock()
	delete(s.instances, id)
	proc := s.proc
	s.mu.Unlock()
	if proc == nil || !alive(proc) {
		return nil
	}
	return proc.Call(ctx, channel.MethodInstanceClose, channel.InstanceRef{Instance: id}, nil)
}

// Capabilities starts the plugin if needed and reports what it can do.
func (s *Supervisor) Capabilities(ctx context.Context) (channel.Capabilities, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	proc, err := s.running(ctx)
	if err != nil {
		return channel.Capabilities{}, err
	}
	return proc.Info.Capabilities, nil
}

// Call sends one request to the plugin, starting it if needed.
func (s *Supervisor) Call(ctx context.Context, method string, params, out any) error {
	s.mu.Lock()
	proc, err := s.running(ctx)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return proc.Call(ctx, method, params, out)
}

func (s *Supervisor) Stop(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	if s.proc != nil {
		s.proc.Stop(ctx)
		s.proc = nil
	}
}

func alive(p *channel.Process) bool {
	select {
	case <-p.Done():
		return false
	default:
		return true
	}
}

// running returns the live process, starting one when the backoff allows. s.mu is held.
func (s *Supervisor) running(ctx context.Context) (*channel.Process, error) {
	if s.stopped {
		return nil, errors.New("channel " + s.manifest.Name + " is stopped")
	}
	if s.proc != nil {
		if alive(s.proc) {
			return s.proc, nil
		}
		// A first crash is restarted at once; one that keeps failing waits longer each time.
		if time.Since(s.started) > s.opt.MaxBackoff {
			s.failures = 0
		} else if s.failures > 0 {
			s.failed()
		} else {
			s.failures = 1
		}
		s.proc.Kill()
		s.proc = nil
	}
	if wait := time.Until(s.notBefore); wait > 0 {
		return nil, channel.Temporary(wait, "channel %s is restarting", s.manifest.Name)
	}
	startCtx, cancel := context.WithTimeout(ctx, s.opt.StartTimeout)
	defer cancel()
	proc, err := channel.Launch(startCtx, s.manifest, s.host, s.opt.Log)
	if err != nil {
		s.failed()
		return nil, channel.Temporary(time.Until(s.notBefore), "%s", err)
	}
	s.proc, s.started = proc, time.Now()
	// A shared instance opens last: when it takes a webhook, every account is known.
	for _, shared := range []bool{false, true} {
		var opening sync.WaitGroup
		slots := make(chan struct{}, openAtOnce)
		for id, in := range s.instances {
			if in.Shared != shared {
				continue
			}
			slots <- struct{}{}
			opening.Go(func() {
				defer safego.Recover("channel.reopen")
				defer func() { <-slots }()
				if err := proc.Call(startCtx, channel.MethodInstanceOpen, in, nil); err != nil {
					s.opt.Log.Warn("channel: instance did not reopen", "channel", s.manifest.Name, "instance", id, "err", err.Error())
				}
			})
		}
		opening.Wait()
	}
	return proc, nil
}

func (s *Supervisor) failed() {
	s.failures++
	delay := s.opt.MaxBackoff
	if shift := s.failures - 1; shift < 16 && s.opt.MinBackoff<<shift < delay {
		delay = s.opt.MinBackoff << shift
	}
	s.notBefore = time.Now().Add(delay)
}
