package sessionstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type cachedMetaEntry struct {
	modNano int64
	size    int64
	meta    Meta
}

var metaFileCache sync.Map // clean meta.json path -> cachedMetaEntry

func forgetCachedMeta(dir string) {
	metaFileCache.Delete(filepath.Join(filepath.Clean(dir), metaFilename))
}

type Meta struct {
	SessionID      string `json:"session_id"`
	AppID          string `json:"app_id,omitempty"`
	UserID         string `json:"user_id,omitempty"`
	FirstSeq       uint64 `json:"first_seq"`
	LastSeq        uint64 `json:"last_seq"`
	EventCount     uint64 `json:"event_count"`
	StartedAtNano  int64  `json:"started_at"`
	UpdatedAtNano  int64  `json:"updated_at"`
	SnapshotCutoff uint64 `json:"snapshot_cutoff,omitempty"`
	SnapshotSHA256 string `json:"snapshot_sha256,omitempty"`
	SnapshotBinary bool   `json:"snapshot_binary,omitempty"`
	Partial        bool   `json:"partial,omitempty"`
	Title          string `json:"title,omitempty"`
	Workspace      string `json:"workspace,omitempty"`
	Workdir        string `json:"workdir,omitempty"`
	WorkspaceAppID string `json:"workspace_app_id,omitempty"`
	EntryAgent     string `json:"entry_agent,omitempty"`
	ContextExtra   string `json:"context,omitempty"`
	Preview        string `json:"preview,omitempty"`
}

func CapPreview(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 80 {
		s = string(r[:79]) + "…"
	}
	return s
}

func ReadMeta(path string) (*Meta, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("meta read: %w", err)
	}
	if len(data) == 0 {
		return nil, nil
	}
	var m Meta
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("meta decode: %w", err)
	}
	return &m, nil
}

func ReadMetaCached(path string) (*Meta, error) {
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		metaFileCache.Delete(clean)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("meta stat: %w", err)
	}
	if info.Size() == 0 {
		return nil, nil
	}
	modNano := info.ModTime().UnixNano()
	sz := info.Size()
	if v, ok := metaFileCache.Load(clean); ok {
		ce := v.(cachedMetaEntry)
		if ce.modNano == modNano && ce.size == sz {
			cp := ce.meta
			return &cp, nil
		}
	}
	m, err := ReadMeta(clean)
	if err != nil || m == nil {
		return m, err
	}
	metaFileCache.Store(clean, cachedMetaEntry{modNano: modNano, size: sz, meta: *m})
	return m, nil
}

func WriteMetaAtomic(dir string, m *Meta, fsync bool) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("meta mkdir: %w", err)
	}
	if m.UpdatedAtNano == 0 {
		m.UpdatedAtNano = time.Now().UnixNano()
	}
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("meta encode: %w", err)
	}
	tmp, err := os.CreateTemp(dir, tmpMetaPrefix+"*")
	if err != nil {
		return fmt.Errorf("meta tmp: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("meta write: %w", err)
	}
	if fsync {
		if err := syncFile(tmp); err != nil {
			tmp.Close()
			return fmt.Errorf("meta sync: %w", err)
		}
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("meta close: %w", err)
	}
	finalPath := filepath.Clean(filepath.Join(dir, metaFilename))
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return fmt.Errorf("meta rename: %w", err)
	}
	if info, stErr := os.Stat(finalPath); stErr == nil {
		metaFileCache.Store(finalPath, cachedMetaEntry{
			modNano: info.ModTime().UnixNano(),
			size:    info.Size(),
			meta:    *m,
		})
	} else {
		metaFileCache.Delete(finalPath)
	}
	noteMeta(dir, m)
	return nil
}
