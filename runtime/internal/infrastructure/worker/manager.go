package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
)

type Manager struct {
	logger *slog.Logger

	mu    sync.RWMutex
	pools map[Kind]*pool
	// spawning holds, for a kind being spawned, a channel closed when the
	// spawn ends, so a call made meanwhile waits for it instead of failing.
	spawning map[Kind]chan struct{}
	stopped  atomic.Bool
	started  atomic.Bool
}

type pool struct {
	spec    Spec
	supers  []*supervisor
	clients []*managedConn
	rr      atomic.Uint64
}

func NewManager(logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{logger: logger, pools: map[Kind]*pool{}}
}

func (m *Manager) Start() error {
	m.started.Store(true)
	return nil
}

func (m *Manager) Spawn(ctx context.Context, spec Spec) error {
	if spec.Kind == "" || spec.Binary == "" {
		return fmt.Errorf("%w: kind and binary required", ErrInvalidSpec)
	}
	spec.applyDefaults()

	done := make(chan struct{})
	m.mu.Lock()
	if m.stopped.Load() {
		m.mu.Unlock()
		return ErrManagerStopped
	}
	if _, ok := m.pools[spec.Kind]; ok {
		m.mu.Unlock()
		return fmt.Errorf("%w: kind %q already registered", ErrInvalidSpec, spec.Kind)
	}
	if m.spawning == nil {
		m.spawning = map[Kind]chan struct{}{}
	}
	m.spawning[spec.Kind] = done
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.spawning, spec.Kind)
		m.mu.Unlock()
		close(done)
	}()

	supers := make([]*supervisor, 0, spec.Count)
	clients := make([]*managedConn, 0, spec.Count)
	var startErrs []error
	for i := 0; i < spec.Count; i++ {
		id := fmt.Sprintf("%s#%d", spec.Kind, i)
		sup := newSupervisor(id, spec, m.logger)
		mc := &managedConn{sup: sup, secret: sup.envSec}
		supers = append(supers, sup)
		clients = append(clients, mc)
		if err := sup.Start(ctx); err != nil {
			startErrs = append(startErrs, fmt.Errorf("%s: %w", id, err))
			continue
		}
		m.logger.Info("worker: instance ready",
			slog.String("id", id),
			slog.String("kind", string(spec.Kind)),
			slog.String("addr", *sup.address.Load()))
	}

	p := &pool{spec: spec, supers: supers, clients: clients}
	m.mu.Lock()
	_, taken := m.pools[spec.Kind]
	if taken || m.stopped.Load() {
		m.mu.Unlock()
		for i, s := range supers {
			_ = clients[i].Close()
			stopCtx, cancel := context.WithTimeout(context.Background(), spec.StopTimeout+time.Second)
			_ = s.Stop(stopCtx)
			cancel()
		}
		if !taken {
			return ErrManagerStopped
		}
		return fmt.Errorf("%w: kind %q already registered", ErrInvalidSpec, spec.Kind)
	}
	m.pools[spec.Kind] = p
	m.mu.Unlock()

	if len(startErrs) > 0 {
		return errors.Join(startErrs...)
	}
	return nil
}

func (m *Manager) Pool(kind Kind) []Handle {
	m.mu.RLock()
	p, ok := m.pools[kind]
	m.mu.RUnlock()
	if !ok {
		return nil
	}
	out := make([]Handle, 0, len(p.supers))
	for _, s := range p.supers {
		out = append(out, s.snapshot())
	}
	return out
}

// Pick returns a connection to a healthy instance of kind. While the kind is
// still being spawned, it waits for the spawn to end, within ctx.
func (m *Manager) Pick(ctx context.Context, kind Kind) (Conn, error) {
	conn, err := m.pick(ctx, kind)
	if !errors.Is(err, ErrNoHealthyWorker) {
		return conn, err
	}
	m.mu.RLock()
	done := m.spawning[kind]
	m.mu.RUnlock()
	if done == nil {
		return nil, err
	}
	select {
	case <-done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return m.pick(ctx, kind)
}

func (m *Manager) pick(ctx context.Context, kind Kind) (Conn, error) {
	if m.stopped.Load() {
		return nil, ErrManagerStopped
	}
	m.mu.RLock()
	p, ok := m.pools[kind]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrNoHealthyWorker
	}
	for tries := 0; tries < len(p.clients)*2; tries++ {
		idx := int(p.rr.Add(1)-1) % len(p.clients)
		mc := p.clients[idx]
		if mc.sup.status.Load() == int32(StatusReady) || mc.sup.status.Load() == int32(StatusRunning) {
			conn, err := mc.ensureConn(ctx)
			if err != nil {
				continue
			}
			conn.Connect()
			if st := conn.GetState(); st == connectivity.TransientFailure || st == connectivity.Shutdown {
				continue
			}
			return &pickedConn{mc: mc, conn: conn}, nil
		}
	}
	return nil, ErrNoHealthyWorker
}

func (m *Manager) Stop(ctx context.Context) error {
	if !m.stopped.CompareAndSwap(false, true) {
		return nil
	}
	m.mu.Lock()
	pools := make([]*pool, 0, len(m.pools))
	for _, p := range m.pools {
		pools = append(pools, p)
	}
	starting := make([]chan struct{}, 0, len(m.spawning))
	for _, done := range m.spawning {
		starting = append(starting, done)
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	var stopMu sync.Mutex
	var stopErrs []error
	for _, p := range pools {
		for i, s := range p.supers {
			wg.Add(1)
			s := s
			mc := p.clients[i]
			go func() {
				defer safego.Recover("worker.Stop")
				defer wg.Done()
				_ = mc.Close()
				stopCtx, cancel := context.WithTimeout(context.Background(), p.spec.StopTimeout+1*time.Second)
				defer cancel()
				if err := s.Stop(stopCtx); err != nil {
					stopMu.Lock()
					stopErrs = append(stopErrs, err)
					stopMu.Unlock()
				}
			}()
		}
	}
	wg.Wait()
	for _, done := range starting {
		select {
		case <-done:
		case <-ctx.Done():
			stopErrs = append(stopErrs, ctx.Err())
		}
	}
	if len(stopErrs) > 0 {
		return errors.Join(stopErrs...)
	}
	return nil
}

type Stats struct {
	Pools map[Kind]PoolStats
}
type PoolStats struct {
	Total    int
	Ready    int
	Failed   int
	Restarts int
}

func (m *Manager) Stats() Stats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := Stats{Pools: make(map[Kind]PoolStats, len(m.pools))}
	for k, p := range m.pools {
		ps := PoolStats{Total: len(p.supers)}
		for _, s := range p.supers {
			st := Status(s.status.Load())
			switch st {
			case StatusReady, StatusRunning:
				ps.Ready++
			case StatusFailed:
				ps.Failed++
			}
			ps.Restarts += int(s.restarts.Load())
		}
		out.Pools[k] = ps
	}
	return out
}

const connPoolSize = 8

type connSlot struct {
	mu       sync.Mutex
	conn     atomic.Pointer[grpc.ClientConn]
	connAddr atomic.Pointer[string]
}

type managedConn struct {
	sup    *supervisor
	secret string

	slotRR atomic.Uint64

	slots [connPoolSize]connSlot
}

func (m *managedConn) ensureConn(ctx context.Context) (*grpc.ClientConn, error) {
	addrPtr := m.sup.address.Load()
	if addrPtr == nil || *addrPtr == "" {
		return nil, ErrNoHealthyWorker
	}
	target := *addrPtr
	idx := int(m.slotRR.Add(1)-1) % connPoolSize
	return m.ensureSlot(idx, target)
}

func (m *managedConn) ensureSlot(idx int, target string) (*grpc.ClientConn, error) {
	slot := &m.slots[idx]
	if p := slot.conn.Load(); p != nil {
		if a := slot.connAddr.Load(); a != nil && *a == target {
			if p.GetState().String() != "SHUTDOWN" {
				return p, nil
			}
		}
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if p := slot.conn.Load(); p != nil {
		if a := slot.connAddr.Load(); a != nil && *a == target && p.GetState().String() != "SHUTDOWN" {
			return p, nil
		}
		_ = p.Close()
		slot.conn.Store(nil)
		slot.connAddr.Store(nil)
	}
	conn, err := m.dial(target)
	if err != nil {
		return nil, err
	}
	slot.conn.Store(conn)
	tgt := target
	slot.connAddr.Store(&tgt)
	return conn, nil
}

func (m *managedConn) dial(target string) (*grpc.ClientConn, error) {
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		// Match the worker server's raised message ceiling so image-carrying
		// requests aren't rejected with ResourceExhausted (default is 4 MiB).
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(maxWorkerMsgBytes),
			grpc.MaxCallSendMsgSize(maxWorkerMsgBytes),
		),
		grpc.WithUnaryInterceptor(m.unaryAuthInterceptor()),
		grpc.WithStreamInterceptor(m.streamAuthInterceptor()),
	}
	dialTarget := target
	if path, ok := strings.CutPrefix(target, "unix:"); ok {
		dialTarget = "passthrough:///" + path
		opts = append(opts, grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}))
	}
	// A call is never replayed by gRPC, and keeping every request for a replay
	// costs its whole size for as long as the model answers.
	opts = append(opts, grpc.WithDisableRetry())
	conn, err := grpc.NewClient(dialTarget, opts...)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", target, err)
	}
	return conn, nil
}

func (m *managedConn) unaryAuthInterceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx = metadata.AppendToOutgoingContext(ctx,
			HeaderSecret, m.secret,
			HeaderWorkerKind, string(m.sup.spec.Kind))
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

func (m *managedConn) streamAuthInterceptor() grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		ctx = metadata.AppendToOutgoingContext(ctx,
			HeaderSecret, m.secret,
			HeaderWorkerKind, string(m.sup.spec.Kind))
		return streamer(ctx, desc, cc, method, opts...)
	}
}

func (m *managedConn) GRPC() *grpc.ClientConn {
	addrPtr := m.sup.address.Load()
	if addrPtr == nil || *addrPtr == "" {
		for i := range m.slots {
			if p := m.slots[i].conn.Load(); p != nil {
				return p
			}
		}
		return nil
	}
	idx := int(m.slotRR.Add(1)-1) % connPoolSize
	conn, _ := m.ensureSlot(idx, *addrPtr)
	return conn
}

func (m *managedConn) Handle() Handle { return m.sup.snapshot() }

func (m *managedConn) Close() error {
	var first error
	for i := range m.slots {
		slot := &m.slots[i]
		slot.mu.Lock()
		if p := slot.conn.Load(); p != nil {
			if err := p.Close(); err != nil && first == nil {
				first = err
			}
			slot.conn.Store(nil)
			slot.connAddr.Store(nil)
		}
		slot.mu.Unlock()
	}
	return first
}

type pickedConn struct {
	mc   *managedConn
	conn *grpc.ClientConn
}

func (p *pickedConn) GRPC() *grpc.ClientConn { return p.conn }
func (p *pickedConn) Handle() Handle         { return p.mc.sup.snapshot() }
func (p *pickedConn) Close() error           { return nil }

func HealthCheck(ctx context.Context, c Conn, service string) (grpc_health_v1.HealthCheckResponse_ServingStatus, error) {
	cli := grpc_health_v1.NewHealthClient(c.GRPC())
	resp, err := cli.Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: service})
	if err != nil {
		return grpc_health_v1.HealthCheckResponse_NOT_SERVING, err
	}
	return resp.Status, nil
}
