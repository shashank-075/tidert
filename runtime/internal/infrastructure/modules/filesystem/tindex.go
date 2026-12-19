package filesystem

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	csindex "github.com/tidert/tidert/runtime/internal/infrastructure/csearch/index"
	csregexp "github.com/tidert/tidert/runtime/internal/infrastructure/csearch/regexp"
	"github.com/tidert/tidert/runtime/internal/platform/safego"
)

const (
	tindexTTL          = 10 * time.Minute
	tindexDirtyFloor   = 64
	tindexDirtyPercent = 4
	tindexMaxRoots     = 6
)

type tindexState int

const (
	tsIdle tindexState = iota
	tsReady
)

type tindex struct {
	root     string
	file     string
	maxBytes int64

	mu        sync.Mutex
	state     tindexState
	building  bool
	ix        *csindex.Index
	openPath  string
	gen       int
	nfiles    int
	builtAt   time.Time
	unindexed map[string]struct{}
	dirty     map[string]int64
	usedAt    time.Time
}

type tindexManager struct {
	mu       sync.Mutex
	cacheDir string
	byRoot   map[string]*tindex
}

var tindexes = &tindexManager{byRoot: map[string]*tindex{}}

func (m *tindexManager) dir() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cacheDir == "" {
		d := filepath.Join(os.TempDir(), "tide-tindex")
		_ = os.MkdirAll(d, 0o700)
		m.cacheDir = d
	}
	return m.cacheDir
}

func (m *tindexManager) get(root string, maxBytes int64) *tindex {
	dir := m.dir()
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.byRoot[root]; ok {
		return t
	}
	if len(m.byRoot) >= tindexMaxRoots {
		m.evictLRULocked()
	}
	sum := sha256.Sum256([]byte(root))
	t := &tindex{
		root:     root,
		file:     filepath.Join(dir, hex.EncodeToString(sum[:12])),
		maxBytes: maxBytes,
	}
	m.byRoot[root] = t
	return t
}

func (m *tindexManager) markDirty(abs string) {
	now := time.Now().UnixNano()
	m.mu.Lock()
	roots := make([]*tindex, 0, len(m.byRoot))
	for _, t := range m.byRoot {
		roots = append(roots, t)
	}
	m.mu.Unlock()
	for _, t := range roots {
		if underRoot(t.root, abs) {
			t.markDirty(abs, now)
		}
	}
}

func underRoot(root, p string) bool {
	if p == root {
		return true
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (m *tindexManager) evictLRULocked() {
	var oldestKey string
	var oldest time.Time
	for k, t := range m.byRoot {
		t.mu.Lock()
		u := t.usedAt
		t.mu.Unlock()
		if oldestKey == "" || u.Before(oldest) {
			oldestKey, oldest = k, u
		}
	}
	if oldestKey == "" {
		return
	}
	victim := m.byRoot[oldestKey]
	delete(m.byRoot, oldestKey)
	victim.mu.Lock()
	if victim.ix != nil {
		_ = victim.ix.Close()
		victim.ix = nil
	}
	if victim.openPath != "" {
		_ = os.Remove(victim.openPath)
		victim.openPath = ""
	}
	victim.state = tsIdle
	victim.mu.Unlock()
}

func (t *tindex) markDirty(abs string, nowNano int64) {
	t.mu.Lock()
	if t.dirty == nil {
		t.dirty = map[string]int64{}
	}
	t.dirty[abs] = nowNano
	t.mu.Unlock()
}

func (t *tindex) maybeBuild() {
	t.mu.Lock()
	if t.building {
		t.mu.Unlock()
		return
	}
	if t.state == tsReady && !t.staleLocked() {
		t.mu.Unlock()
		return
	}
	t.building = true
	t.mu.Unlock()
	safego.Go("filesystem.build", func() { t.build() })
}

func (t *tindex) staleLocked() bool {
	if time.Since(t.builtAt) > tindexTTL {
		return true
	}
	threshold := tindexDirtyFloor
	if p := t.nfiles / tindexDirtyPercent; p > threshold {
		threshold = p
	}
	return len(t.dirty) > threshold
}

type tindexBuild struct {
	gen       int
	startedAt int64
	ok        bool
	ix        *csindex.Index
	path      string
	nfiles    int
	unindexed map[string]struct{}
}

func (t *tindex) build() {
	gen := t.begin()
	t.install(gen, t.collect(gen))
}

func (t *tindex) begin() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.gen++
	return t.gen
}

func (t *tindex) collect(gen int) tindexBuild {
	b := tindexBuild{gen: gen, startedAt: time.Now().UnixNano()}
	b.ok, b.ix, b.path, b.nfiles, b.unindexed = t.buildLocked(gen)
	return b
}

func (t *tindex) install(gen int, b tindexBuild) {
	t.mu.Lock()
	if gen != t.gen {
		t.mu.Unlock()
		if b.ix != nil {
			_ = b.ix.Close()
		}
		if b.path != "" {
			_ = os.Remove(b.path)
		}
		return
	}
	t.building = false
	if !b.ok {
		t.mu.Unlock()
		return
	}
	oldIx, oldPath := t.ix, t.openPath
	t.ix = b.ix
	t.openPath = b.path
	t.nfiles = b.nfiles
	t.unindexed = b.unindexed
	t.builtAt = time.Now()
	t.state = tsReady

	for p, ts := range t.dirty {
		if ts < b.startedAt {
			delete(t.dirty, p)
		}
	}
	t.mu.Unlock()

	if oldIx != nil {
		_ = oldIx.Close()
	}
	if oldPath != "" && oldPath != b.path {
		_ = os.Remove(oldPath)
	}
}

func (t *tindex) buildLocked(gen int) (ok bool, ix *csindex.Index, path string, nfiles int, unindexed map[string]struct{}) {
	defer func() {
		if r := recover(); r != nil {
			ok, ix, path, nfiles, unindexed = false, nil, "", 0, nil
		}
	}()

	tmp := fmt.Sprintf("%s.%d.building", t.file, gen)
	final := fmt.Sprintf("%s.%d.idx", t.file, gen)
	_ = os.Remove(tmp)

	var attempted []string
	peekBuf := make([]byte, 8192)
	w := csindex.Create(tmp)
	for _, p := range t.collectIndexable() {
		r, closeFn, good := openForIndexBuf(p, t.maxBytes, peekBuf)
		if !good {
			continue
		}
		w.Add(p, r)
		closeFn()
		attempted = append(attempted, p)
	}
	w.Flush()
	if err := w.Close(); err != nil {
		_ = os.Remove(tmp)
		return false, nil, "", 0, nil
	}

	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return false, nil, "", 0, nil
	}

	ix = csindex.Open(final)
	indexed := make(map[string]struct{}, ix.NumFiles())
	for id := 0; id < ix.NumFiles(); id++ {
		indexed[ix.Name(uint32(id))] = struct{}{}
	}

	unindexed = map[string]struct{}{}
	for _, p := range attempted {
		if _, in := indexed[p]; !in {
			unindexed[p] = struct{}{}
		}
	}
	return true, ix, final, len(attempted), unindexed
}

func (t *tindex) collectIndexable() []string {
	var out []string
	_ = filepath.WalkDir(t.root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if isSkipped(d.Name(), p) && p != t.root {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func (t *tindex) candidates(pattern string) (paths []string, usable bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.usedAt = time.Now()
	if t.state != tsReady || t.ix == nil {
		return nil, false
	}
	defer func() {
		if r := recover(); r != nil {
			if t.ix != nil {
				_ = t.ix.Close()
			}
			t.ix = nil
			t.state = tsIdle
			paths, usable = nil, false
		}
	}()

	re, err := csregexp.Compile(pattern)
	if err != nil {
		return nil, false
	}
	q := csindex.RegexpQuery(re.Syntax)
	if q.Op == csindex.QAll {
		return nil, false
	}

	ids := t.ix.PostingQuery(q)
	set := make(map[string]struct{}, len(ids)+len(t.unindexed)+len(t.dirty))
	for _, id := range ids {
		set[t.ix.Name(id)] = struct{}{}
	}
	for p := range t.unindexed {
		set[p] = struct{}{}
	}
	for p := range t.dirty {
		set[p] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	return out, true
}

func openForIndex(path string, maxBytes int64) (io.Reader, func(), bool) {
	return openForIndexBuf(path, maxBytes, make([]byte, 8192))
}

func openForIndexBuf(path string, maxBytes int64, peekBuf []byte) (io.Reader, func(), bool) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil, nil, false
	}
	limit := maxBytes
	if limit <= 0 {
		limit = 10 << 20
	}
	if sz := st.Size(); sz == 0 || sz > limit {
		return nil, nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, false
	}
	n, _ := io.ReadFull(f, peekBuf)
	peek := peekBuf[:n]
	if isBinary(peek) {
		_ = f.Close()
		return nil, nil, false
	}
	return io.MultiReader(bytes.NewReader(peek), f), func() { _ = f.Close() }, true
}

func (m *tindexManager) purgeIdle(now time.Time) {
	m.mu.Lock()
	var victims []*tindex
	for k, t := range m.byRoot {
		t.mu.Lock()
		last := t.usedAt
		if last.IsZero() {
			last = t.builtAt
		}
		idle := !t.building && t.state == tsReady && !last.IsZero() && now.Sub(last) > tindexTTL
		t.mu.Unlock()
		if idle {
			victims = append(victims, t)
			delete(m.byRoot, k)
		}
	}
	m.mu.Unlock()

	for _, victim := range victims {
		victim.mu.Lock()
		if victim.ix != nil {
			_ = victim.ix.Close()
			victim.ix = nil
		}
		if victim.openPath != "" {
			_ = os.Remove(victim.openPath)
			victim.openPath = ""
		}
		victim.unindexed = nil
		victim.dirty = nil
		victim.state = tsIdle
		victim.mu.Unlock()
	}
}

func PurgeIdleCaches() {
	now := time.Now()
	tindexes.purgeIdle(now)
	sindexes.purgeIdle(now)
	purgeIdleCGraphs(now)
}
