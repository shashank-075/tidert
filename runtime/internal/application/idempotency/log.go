// Package idempotency remembers the answers given under an Idempotency-Key, so a request sent again gets the first
// answer instead of acting twice. It keeps them in files of its own, appended and synced like the session journal, and
// an index in memory: a message sent with a key costs no database query.
package idempotency

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// State is what Begin found for a key.
type State int

const (
	// Started: the key is new and now reserved; the caller runs the request, then calls Finish or Release.
	Started State = iota
	// Replay: the request already ran; the caller returns the first answer.
	Replay
	// Running: the same request is still running.
	Running
	// Reused: the key was used with a different request.
	Reused
)

// Answer is a stored response.
type Answer struct {
	Status int
	Body   []byte
}

// Options configures a Log.
type Options struct {
	// Keep is how long a key is remembered.
	Keep time.Duration
	// Stale is after how long a request that never finished may run again.
	Stale time.Duration
	// Rotate is how long one file is written before the next one starts. Files are removed whole, once all they hold
	// is older than Keep.
	Rotate time.Duration
	// Sync waits for the disk at each write.
	Sync bool
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

const fileExt = ".log"

type record struct {
	Key     string `json:"k"`
	Hash    string `json:"h,omitempty"`
	Started int64  `json:"t"`
	At      int64  `json:"a"`
	Status  int    `json:"s,omitempty"`
	Body    []byte `json:"b,omitempty"`
	Forgot  bool   `json:"x,omitempty"`
}

type entry struct {
	hash    string
	started int64
	status  int
	file    *file
	off     int64
	size    int
}

type file struct {
	f    *os.File
	size int64
	last int64
	keys []string
}

// Log is safe for concurrent use.
type Log struct {
	dir string
	o   Options

	mu      sync.Mutex
	index   map[string]*entry
	files   []*file
	cur     *file
	opened  time.Time
	written uint64
	closed  bool

	syncMu sync.Mutex
	synced uint64
}

// Open reads the keys still remembered in dir and starts a new file there.
func Open(dir string, o Options) (*Log, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("idempotency: %w", err)
	}
	names, err := filepath.Glob(filepath.Join(dir, "*"+fileExt))
	if err != nil {
		return nil, fmt.Errorf("idempotency: %w", err)
	}
	sort.Strings(names)
	l := &Log{dir: dir, o: o, index: map[string]*entry{}}
	for _, name := range names {
		if err := l.load(name); err != nil {
			l.closeFiles()
			return nil, fmt.Errorf("idempotency: %s: %w", filepath.Base(name), err)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.rotate(); err != nil {
		l.closeFiles()
		return nil, err
	}
	return l, nil
}

// load indexes one file. Its last line may have been cut by a crash: it was never acknowledged, so it is left out.
func (l *Log) load(name string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	fl := &file{f: f}
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			f.Close()
			return err
		}
		var rec record
		if json.Unmarshal(line, &rec) == nil && rec.Key != "" {
			l.apply(fl, rec, fl.size, len(line))
		}
		fl.size += int64(len(line))
	}
	l.files = append(l.files, fl)
	return nil
}

func (l *Log) apply(fl *file, rec record, off int64, size int) {
	fl.last = max(fl.last, rec.At)
	if rec.Forgot {
		delete(l.index, rec.Key)
		return
	}
	l.index[rec.Key] = &entry{hash: rec.Hash, started: rec.Started, status: rec.Status, file: fl, off: off, size: size}
	fl.keys = append(fl.keys, rec.Key)
}

// Begin reserves the key for a request, or says what became of the request that holds it. The reservation is on disk
// when it returns Started.
func (l *Log) Begin(scope, key, hash string) (State, Answer, error) {
	k := scope + "\n" + key
	l.mu.Lock()
	now := l.o.Now()
	if e := l.index[k]; e != nil && now.Sub(time.Unix(0, e.started)) < l.o.Keep {
		switch {
		case e.hash != hash:
			l.mu.Unlock()
			return Reused, Answer{}, nil
		case e.status != 0:
			a, err := l.read(e)
			l.mu.Unlock()
			return Replay, a, err
		case now.Sub(time.Unix(0, e.started)) < l.o.Stale:
			l.mu.Unlock()
			return Running, Answer{}, nil
		}
	}
	n, err := l.write(record{Key: k, Hash: hash, Started: now.UnixNano(), At: now.UnixNano()})
	l.mu.Unlock()
	if err != nil {
		return Started, Answer{}, err
	}
	if err := l.commit(n); err != nil {
		_ = l.Release(scope, key)
		return Started, Answer{}, err
	}
	return Started, Answer{}, nil
}

// Finish stores the answer of the request that holds the key.
func (l *Log) Finish(scope, key string, a Answer) error {
	k := scope + "\n" + key
	l.mu.Lock()
	e := l.index[k]
	if e == nil {
		l.mu.Unlock()
		return nil
	}
	n, err := l.write(record{Key: k, Hash: e.hash, Started: e.started, At: l.o.Now().UnixNano(), Status: a.Status, Body: a.Body})
	l.mu.Unlock()
	if err != nil {
		return err
	}
	return l.commit(n)
}

// Release forgets the key: the request did not act, and may be sent again.
func (l *Log) Release(scope, key string) error {
	k := scope + "\n" + key
	l.mu.Lock()
	n, err := l.write(record{Key: k, At: l.o.Now().UnixNano(), Forgot: true})
	if err != nil {
		delete(l.index, k)
	}
	l.mu.Unlock()
	if err != nil {
		return err
	}
	return l.commit(n)
}

// Import records a request remembered elsewhere, started at the given time. A key the log already holds is left as it is.
func (l *Log) Import(scope, key, hash string, started time.Time, a Answer) error {
	k := scope + "\n" + key
	l.mu.Lock()
	if l.index[k] != nil {
		l.mu.Unlock()
		return nil
	}
	n, err := l.write(record{Key: k, Hash: hash, Started: started.UnixNano(), At: l.o.Now().UnixNano(), Status: a.Status, Body: a.Body})
	l.mu.Unlock()
	if err != nil {
		return err
	}
	return l.commit(n)
}

// Close ends the log; what was acknowledged is on disk.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	err := l.cur.f.Sync()
	l.closeFiles()
	return err
}

func (l *Log) closeFiles() {
	for _, fl := range l.files {
		_ = fl.f.Close()
	}
}

func (l *Log) read(e *entry) (Answer, error) {
	line := make([]byte, e.size)
	if _, err := e.file.f.ReadAt(line, e.off); err != nil {
		return Answer{}, fmt.Errorf("idempotency: read an answer: %w", err)
	}
	var rec record
	if err := json.Unmarshal(line, &rec); err != nil {
		return Answer{}, fmt.Errorf("idempotency: read an answer: %w", err)
	}
	return Answer{Status: rec.Status, Body: rec.Body}, nil
}

// write appends a record under l.mu and returns its number, for commit.
func (l *Log) write(rec record) (uint64, error) {
	if l.closed {
		return 0, errors.New("idempotency: closed")
	}
	if l.o.Now().Sub(l.opened) >= l.o.Rotate {
		if err := l.rotate(); err != nil {
			return 0, err
		}
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return 0, fmt.Errorf("idempotency: %w", err)
	}
	line = append(line, '\n')
	if _, err := l.cur.f.WriteAt(line, l.cur.size); err != nil {
		return 0, fmt.Errorf("idempotency: %w", err)
	}
	l.apply(l.cur, rec, l.cur.size, len(line))
	l.cur.size += int64(len(line))
	l.written++
	return l.written, nil
}

// commit returns once record n is on disk. Requests that wait together share one sync.
func (l *Log) commit(n uint64) error {
	if !l.o.Sync {
		return nil
	}
	l.syncMu.Lock()
	defer l.syncMu.Unlock()
	if l.synced >= n {
		return nil
	}
	l.mu.Lock()
	upTo, f, closed := l.written, l.cur.f, l.closed
	l.mu.Unlock()
	if closed {
		return nil
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("idempotency: %w", err)
	}
	l.synced = upTo
	return nil
}

// rotate starts a new file under l.mu, the previous one on disk, and removes the files that hold nothing to remember.
func (l *Log) rotate() error {
	now := l.o.Now()
	if l.cur != nil {
		if err := l.cur.f.Sync(); err != nil {
			return fmt.Errorf("idempotency: %w", err)
		}
	}
	f, err := os.OpenFile(filepath.Join(l.dir, fmt.Sprintf("%020d%s", now.UnixNano(), fileExt)), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("idempotency: %w", err)
	}
	if d, err := os.Open(l.dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	l.cur, l.opened = &file{f: f, last: now.UnixNano()}, now
	l.files = append(l.files, l.cur)

	kept := l.files[:0]
	for _, fl := range l.files {
		if fl == l.cur || now.Sub(time.Unix(0, fl.last)) < l.o.Keep {
			kept = append(kept, fl)
			continue
		}
		for _, k := range fl.keys {
			if e := l.index[k]; e != nil && e.file == fl {
				delete(l.index, k)
			}
		}
		_ = fl.f.Close()
		if err := os.Remove(fl.f.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("idempotency: %w", err)
		}
	}
	l.files = kept
	return nil
}
