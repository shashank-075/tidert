// Package singleton keeps one daemon per machine.
//
// Two daemons on two ports is not a lesser version of the problem: they share
// the same SQLite database, the same installed-apps directory and the same
// session store, so the second one corrupts the first's state while both look
// healthy. The client can adopt a running daemon, but that is a convenience -
// the guarantee has to live here, where nothing can route around it.
//
// An OS-level exclusive file lock is what makes it a guarantee: the kernel
// releases it when the process dies, however it dies, so a crash or a kill -9
// never leaves a stale lock behind the way a PID file does.
package singleton

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Lock is a held exclusive lock. Release it to let another process take over.
type Lock struct {
	f *os.File
}

// ErrAlreadyRunning reports another live daemon holding the lock.
type ErrAlreadyRunning struct {
	Path string
}

func (e *ErrAlreadyRunning) Error() string {
	return fmt.Sprintf("another tided is already running (lock held on %s)", e.Path)
}

// Acquire takes the machine-wide daemon lock, or reports who holds it.
func Acquire(dir string) (*Lock, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("singleton: prepare %s: %w", dir, err)
	}
	path := filepath.Join(dir, "tided.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("singleton: open %s: %w", path, err)
	}
	held, err := tryLock(f)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("singleton: lock %s: %w", path, err)
	}
	if !held {
		_ = f.Close()
		return nil, &ErrAlreadyRunning{Path: path}
	}
	// Record who holds it. Purely informational - the lock is the truth.
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(fmt.Sprintf("%d\n", os.Getpid())), 0)
	return &Lock{f: f}, nil
}

// Release drops the lock. Safe to call twice.
func (l *Lock) Release() {
	if l == nil || l.f == nil {
		return
	}
	_ = unlock(l.f)
	_ = l.f.Close()
	l.f = nil
}

func WritePortFile(dir, host string, port int) error {
	path := filepath.Join(dir, "daemon.json")
	tmp := path + fmt.Sprintf(".tmp.%d", os.Getpid())
	body, err := json.Marshal(map[string]any{"host": host, "port": port, "pid": os.Getpid()})
	if err != nil {
		return err
	}
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return fmt.Errorf("singleton: write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("singleton: rename %s: %w", tmp, err)
	}
	return nil
}

func RemovePortFile(dir string) {
	_ = os.Remove(filepath.Join(dir, "daemon.json"))
}

func ReadPortFile(dir string) (int, bool) {
	body, err := os.ReadFile(filepath.Join(dir, "daemon.json"))
	if err != nil {
		return 0, false
	}
	var v struct {
		Port int `json:"port"`
	}
	if err := json.Unmarshal(body, &v); err != nil || v.Port <= 0 {
		return 0, false
	}
	return v.Port, true
}
