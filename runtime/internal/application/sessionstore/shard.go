package sessionstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

type encodeBuf struct {
	buf *bytes.Buffer
	enc *json.Encoder
}

var encoderPool = sync.Pool{
	New: func() any {
		b := &bytes.Buffer{}
		b.Grow(512)
		e := json.NewEncoder(b)
		e.SetEscapeHTML(false)
		return &encodeBuf{buf: b, enc: e}
	},
}

var (
	ErrQueueFull   = errors.New("flusher: shard queue full")
	ErrFlusherStop = errors.New("flusher: stopped")
)

type shardConfig struct {
	id              int
	paths           Paths
	queueCap        int
	batchMax        int
	flushInterval   time.Duration
	fsync           bool
	fdCacheCap      int
	syncParallel    int
	perSidQuotaPct  int
	writeErrHandler func(err error, sid string)
}

type queuedEvent struct {
	ev      Event
	ack     chan error
	barrier bool
}

type shard struct {
	cfg shardConfig

	queue chan *queuedEvent // pointers: the buffer is allocated up front
	stop  chan struct{}
	done  chan struct{}

	cache *fdCache

	mu          sync.Mutex
	sidPending  map[string]int
	perSidQuota int

	workerGrouped map[string]*sidBuf
	// unnamed: files this shard created whose directories are not synced yet.
	unnamed map[string]struct{}

	written  atomic.Uint64
	dropped  atomic.Uint64
	batches  atomic.Uint64
	lastSize atomic.Int64
	queued   atomic.Int64
	inFlight atomic.Int64
	started  atomic.Bool
}

func newShard(cfg shardConfig) *shard {
	if cfg.queueCap <= 0 {
		cfg.queueCap = 16384
	}
	if cfg.batchMax <= 0 {
		cfg.batchMax = 500
	}
	if cfg.flushInterval <= 0 {
		cfg.flushInterval = 25 * time.Millisecond
	}
	if cfg.fdCacheCap <= 0 {
		cfg.fdCacheCap = 512
	}
	if cfg.perSidQuotaPct <= 0 || cfg.perSidQuotaPct > 100 {
		cfg.perSidQuotaPct = 12
	}
	s := &shard{
		cfg:           cfg,
		queue:         make(chan *queuedEvent, cfg.queueCap),
		stop:          make(chan struct{}),
		done:          make(chan struct{}),
		cache:         newFDCache(cfg.fdCacheCap),
		sidPending:    make(map[string]int),
		workerGrouped: make(map[string]*sidBuf, 4),
		unnamed:       map[string]struct{}{},
	}
	s.perSidQuota = max(1, cfg.queueCap*cfg.perSidQuotaPct/100)
	return s
}

func (s *shard) start() {
	if !s.started.CompareAndSwap(false, true) {
		return
	}
	safego.Go("sessionstore.run", func() { s.run() })
}

func (s *shard) stopAndDrain(ctx context.Context) error {
	if !s.started.Load() {
		return nil
	}
	close(s.stop)
	select {
	case <-s.done:
		s.cache.Close()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *shard) tryEnqueue(ev Event) error {
	if !s.started.Load() {
		return ErrFlusherStop
	}
	sid := ev.SessionID
	if sid == "" {
		return errors.New("flusher: empty session_id")
	}

	s.mu.Lock()
	pending := s.sidPending[sid]
	if pending >= s.perSidQuota && len(s.queue) > cap(s.queue)/2 {
		s.mu.Unlock()
		s.dropped.Add(1)
		return ErrQueueFull
	}
	s.mu.Unlock()

	select {
	case s.queue <- &queuedEvent{ev: ev}:
		s.mu.Lock()
		s.sidPending[sid]++
		s.mu.Unlock()
		s.queued.Add(1)
		return nil
	default:
		s.dropped.Add(1)
		return ErrQueueFull
	}
}

func (s *shard) tryEnqueueBlocking(ctx context.Context, ev Event) error {
	if !s.started.Load() {
		return ErrFlusherStop
	}
	sid := ev.SessionID
	if sid == "" {
		return errors.New("flusher: empty session_id")
	}

	s.mu.Lock()
	pending := s.sidPending[sid]
	if pending >= s.perSidQuota && len(s.queue) > cap(s.queue)/2 {
		s.mu.Unlock()
		s.dropped.Add(1)
		return ErrQueueFull
	}
	s.mu.Unlock()

	select {
	case s.queue <- &queuedEvent{ev: ev}:
		s.mu.Lock()
		s.sidPending[sid]++
		s.mu.Unlock()
		s.queued.Add(1)
		return nil
	case <-ctx.Done():
		s.dropped.Add(1)
		return ctx.Err()
	case <-s.stop:
		return ErrFlusherStop
	}
}

func (s *shard) tryEnqueueDurable(ctx context.Context, ev Event) error {
	if !s.started.Load() {
		return ErrFlusherStop
	}
	sid := ev.SessionID
	if sid == "" {
		return errors.New("flusher: empty session_id")
	}

	s.mu.Lock()
	pending := s.sidPending[sid]
	if pending >= s.perSidQuota && len(s.queue) > cap(s.queue)/2 {
		s.mu.Unlock()
		s.dropped.Add(1)
		return ErrQueueFull
	}
	s.mu.Unlock()

	ack := make(chan error, 1)
	entry := &queuedEvent{ev: ev, ack: ack}

	select {
	case s.queue <- entry:
		s.mu.Lock()
		s.sidPending[sid]++
		s.mu.Unlock()
		s.queued.Add(1)
	case <-ctx.Done():
		s.dropped.Add(1)
		return ctx.Err()
	case <-s.stop:
		return ErrFlusherStop
	}
	return s.outcome(ack)
}

// outcome waits until a queued event is written or refused. The caller's deadline does not count here: a queued event
// can still reach the disk, and answering "failed" would let the next event take its number, which a reload then drops.
func (s *shard) outcome(ack <-chan error) error {
	select {
	case err := <-ack:
		return err
	case <-s.done:
	}
	select {
	case err := <-ack:
		return err
	default:
		return ErrFlusherStop
	}
}

func (s *shard) tryEnqueueDurableBatch(ctx context.Context, evs []Event) []error {
	res := make([]error, len(evs))
	if len(evs) == 0 {
		return res
	}
	if !s.started.Load() {
		for k := range res {
			res[k] = ErrFlusherStop
		}
		return res
	}
	sid := evs[0].SessionID
	if sid == "" {
		for k := range res {
			res[k] = errors.New("flusher: empty session_id")
		}
		return res
	}

	s.mu.Lock()
	pending := s.sidPending[sid]
	if pending >= s.perSidQuota && len(s.queue) > cap(s.queue)/2 {
		s.mu.Unlock()
		s.dropped.Add(uint64(len(evs)))
		for k := range res {
			res[k] = ErrQueueFull
		}
		return res
	}
	s.mu.Unlock()

	acks := make([]chan error, len(evs))
	var failErr error
	for k := range evs {
		if failErr != nil {
			res[k] = failErr
			s.dropped.Add(1)
			continue
		}
		ack := make(chan error, 1)
		select {
		case s.queue <- &queuedEvent{ev: evs[k], ack: ack}:
			s.mu.Lock()
			s.sidPending[sid]++
			s.mu.Unlock()
			s.queued.Add(1)
			acks[k] = ack
		case <-ctx.Done():
			failErr = ctx.Err()
			res[k] = failErr
		case <-s.stop:
			failErr = ErrFlusherStop
			res[k] = failErr
		default:
			s.dropped.Add(1)
			failErr = ErrQueueFull
			res[k] = failErr
		}
	}

	for k := range acks {
		if acks[k] != nil {
			res[k] = s.outcome(acks[k])
		}
	}
	return res
}

// waitWritten returns once every event queued on this shard before the call
// is on disk.
func (s *shard) waitWritten(ctx context.Context) error {
	ack := make(chan error, 1)
	select {
	case s.queue <- &queuedEvent{ack: ack, barrier: true}:
	case <-ctx.Done():
		return ctx.Err()
	case <-s.stop:
		return ErrFlusherStop
	}
	select {
	case err := <-ack:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return nil
	}
}

func (s *shard) decPending(sid string) {
	s.mu.Lock()
	cur := s.sidPending[sid]
	if cur <= 1 {
		delete(s.sidPending, sid)
	} else {
		s.sidPending[sid] = cur - 1
	}
	s.mu.Unlock()
}

func (s *shard) run() {
	defer close(s.done)

	timer := time.NewTimer(s.cfg.flushInterval)
	timer.Stop()
	defer timer.Stop()
	armed := false

	batch := make([]*queuedEvent, 0, min(s.cfg.batchMax, 64))

	flush := func() {
		if armed {
			timer.Stop()
			armed = false
		}
		if len(batch) == 0 {
			return
		}
		s.writeBatch(batch)
		s.inFlight.Add(-int64(len(batch)))
		clear(batch)
		batch = batch[:0]
	}

	addToBatch := func(qe *queuedEvent) {
		batch = append(batch, qe)
		s.queued.Add(-1)
		s.inFlight.Add(1)
		s.decPending(qe.ev.SessionID)
	}

	passBarrier := func(qe *queuedEvent) {
		flush()
		qe.ack <- nil
	}

	drainPending := func() {
		for {
			select {
			case qe := <-s.queue:
				if qe.barrier {
					passBarrier(qe)
					continue
				}
				addToBatch(qe)
				if len(batch) >= s.cfg.batchMax {
					flush()
				}
			default:
				return
			}
		}
	}

	for {
		stop := func() (stop bool) {
			defer func() {
				if r := recover(); r != nil {
					msg := safego.Report("sessionstore.shard.run", r)
					for _, qe := range batch {
						if qe.ack != nil {
							select {
							case qe.ack <- fmt.Errorf("sessionstore: event not written: %s", msg):
							default:
							}
						}
					}
					s.inFlight.Add(-int64(len(batch)))
					clear(batch)
					batch = batch[:0]
				}
			}()
			select {
			case qe := <-s.queue:
				if qe.barrier {
					passBarrier(qe)
					return false
				}
				addToBatch(qe)
				// A caller waits for this event: write it now, with whatever else
				// is already queued, rather than at the next tick.
				if qe.ack != nil {
					drainPending()
					flush()
				} else if len(batch) >= s.cfg.batchMax {
					flush()
				} else if !armed {
					timer.Reset(s.cfg.flushInterval)
					armed = true
				}
			case <-timer.C:
				armed = false
				flush()
			case <-s.stop:
				drainPending()
				flush()
				return true
			}
			return false
		}()
		if stop {
			return
		}
	}
}

type sidBuf struct {
	events []Event
	acks   []chan error
	buf    []byte
}

var sidBufPool = sync.Pool{New: func() any { return &sidBuf{} }}

// recycle gives the buffers back, unless one huge event made them costly to keep.
func (b *sidBuf) recycle() {
	if cap(b.buf) > 256<<10 || cap(b.events) > 256 {
		return
	}
	clear(b.events)
	clear(b.acks)
	b.events, b.acks, b.buf = b.events[:0], b.acks[:0], b.buf[:0]
	sidBufPool.Put(b)
}

func (s *shard) writeBatch(batch []*queuedEvent) {
	if len(batch) == 0 {
		return
	}
	s.batches.Add(1)
	s.lastSize.Store(int64(len(batch)))

	// The groups of this batch only: nothing is kept per session between two.
	defer func() {
		for sid, gb := range s.workerGrouped {
			delete(s.workerGrouped, sid)
			gb.recycle()
		}
	}()

	for _, qe := range batch {
		gb, ok := s.workerGrouped[qe.ev.SessionID]
		if !ok {
			gb = sidBufPool.Get().(*sidBuf)
			s.workerGrouped[qe.ev.SessionID] = gb
		}
		gb.events = append(gb.events, qe.ev)
		gb.acks = append(gb.acks, qe.ack)
	}

	enc := encoderPool.Get().(*encodeBuf)
	defer encoderPool.Put(enc)

	if s.cfg.fsync {
		s.cache.Hold()
		defer s.cache.Release()
	}
	written := make([]*writtenGroup, 0, len(s.workerGrouped))
	for sid, gb := range s.workerGrouped {
		if w := s.writeGroup(sid, gb, enc); w != nil {
			written = append(written, w)
		}
	}
	if s.cfg.fsync {
		s.syncWritten(written)
	}
	for _, w := range written {
		if w.err != nil {
			s.reportErr(w.err, w.sid)
			s.dropped.Add(uint64(w.encoded))
		} else {
			s.written.Add(uint64(w.encoded))
		}
		signalAcks(w.acks, w.err)
	}
}

type syncJob struct {
	run  func() error
	done func(error)
}

func (j syncJob) safeRun() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("sessionstore: sync not done: %s", safego.Report("sessionstore.shard.sync", r))
		}
	}()
	return j.run()
}

type writtenGroup struct {
	sid     string
	path    string
	f       *os.File
	acks    []chan error
	encoded int
	err     error
}

func (s *shard) syncWritten(written []*writtenGroup) {
	dirs := map[string]error{}
	for _, w := range written {
		if _, ok := s.unnamed[w.path]; ok && w.err == nil {
			for _, d := range dirsUp(filepath.Dir(w.path), s.cfg.paths.Root) {
				dirs[d] = nil
			}
		}
	}
	jobs := make(chan syncJob, len(written)+len(dirs))
	for _, w := range written {
		if w.err == nil {
			jobs <- syncJob{run: func() error { return syncData(w.f) }, done: func(err error) { w.err = err }}
		}
	}
	dirList := make([]string, 0, len(dirs))
	for d := range dirs {
		dirList = append(dirList, d)
	}
	dirErrs := make([]error, len(dirList))
	for i, d := range dirList {
		jobs <- syncJob{run: func() error { return syncDir(d) }, done: func(err error) { dirErrs[i] = err }}
	}
	close(jobs)
	workers := s.cfg.syncParallel
	if workers < 1 {
		workers = 1
	}
	var wg sync.WaitGroup
	for range min(workers, len(jobs)) {
		wg.Add(1)
		safego.Go("sessionstore.shard.sync", func() {
			defer wg.Done()
			for job := range jobs {
				job.done(job.safeRun())
			}
		})
	}
	wg.Wait()
	for i, d := range dirList {
		dirs[d] = dirErrs[i]
	}

	for _, w := range written {
		if w.err != nil {
			w.err = fmt.Errorf("fsync %s: %w", w.path, w.err)
			continue
		}
		if _, ok := s.unnamed[w.path]; !ok {
			continue
		}
		for _, d := range dirsUp(filepath.Dir(w.path), s.cfg.paths.Root) {
			if err := dirs[d]; err != nil {
				w.err = fmt.Errorf("fsync %s: %w", d, err)
				break
			}
		}
		if w.err == nil {
			delete(s.unnamed, w.path)
		}
	}
}

func (s *shard) writeGroup(sid string, gb *sidBuf, enc *encodeBuf) (w *writtenGroup) {
	if len(gb.events) == 0 {
		return nil
	}
	signalled := make([]bool, len(gb.acks))
	defer func() {
		if r := recover(); r != nil {
			msg := safego.Report("sessionstore.shard.write", r)
			s.dropped.Add(uint64(len(gb.events)))
			for i, ack := range gb.acks {
				if ack != nil && !signalled[i] {
					ack <- fmt.Errorf("sessionstore: event not written: %s", msg)
				}
			}
			w = nil
		}
	}()
	sortBySeqWithAcks(gb)
	okAcks := make([]chan error, 0, len(gb.acks))
	okIdx := make([]int, 0, len(gb.acks))
	encoded := 0
	for i := range gb.events {
		enc.buf.Reset()
		if err := enc.enc.Encode(gb.events[i]); err != nil {
			s.reportErr(err, sid)
			s.dropped.Add(1)
			if gb.acks[i] != nil {
				signalled[i] = true
				gb.acks[i] <- err
			}
			continue
		}
		gb.buf = append(gb.buf, enc.buf.Bytes()...)
		if gb.acks[i] != nil {
			okAcks = append(okAcks, gb.acks[i])
			okIdx = append(okIdx, i)
		}
		encoded++
	}
	if len(gb.buf) == 0 {
		return nil
	}
	path, f, err := s.writeSession(sid, gb.buf)
	for _, i := range okIdx {
		signalled[i] = true
	}
	return &writtenGroup{sid: sid, path: path, f: f, acks: okAcks, encoded: encoded, err: err}
}

func signalAcks(acks []chan error, err error) {
	for _, ack := range acks {
		if ack != nil {
			ack <- err
		}
	}
}

func (s *shard) writeSession(sid string, payload []byte) (string, *os.File, error) {
	path := s.cfg.paths.EventsFile(sid)
	f, created, err := s.cache.Get(path)
	if errors.Is(err, fs.ErrNotExist) {
		dir := s.cfg.paths.SessionDir(sid)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return path, nil, fmt.Errorf("mkdir %s: %w", dir, err)
		}
		f, created, err = s.cache.Get(path)
	}
	if err != nil {
		return path, nil, err
	}
	if created {
		s.unnamed[path] = struct{}{}
	}
	if _, err := f.Write(payload); err != nil {
		s.cache.Drop(path)
		return path, nil, fmt.Errorf("write %s: %w", path, err)
	}
	return path, f, nil
}

func (s *shard) reportErr(err error, sid string) {
	if s.cfg.writeErrHandler != nil {
		s.cfg.writeErrHandler(err, sid)
	}
}

func sortBySeqWithAcks(b *sidBuf) {
	for i := 1; i < len(b.events); i++ {
		j := i
		for j > 0 && b.events[j-1].Seq > b.events[j].Seq {
			b.events[j-1], b.events[j] = b.events[j], b.events[j-1]
			b.acks[j-1], b.acks[j] = b.acks[j], b.acks[j-1]
			j--
		}
	}
}

type ShardStats struct {
	ID            int
	Written       uint64
	Dropped       uint64
	Batches       uint64
	LastBatchSize int64
	Queued        int64
	FDCached      int
}

func (s *shard) stats() ShardStats {
	return ShardStats{
		ID:            s.cfg.id,
		Written:       s.written.Load(),
		Dropped:       s.dropped.Load(),
		Batches:       s.batches.Load(),
		LastBatchSize: s.lastSize.Load(),
		Queued:        s.queued.Load(),
		FDCached:      s.cache.Len(),
	}
}
