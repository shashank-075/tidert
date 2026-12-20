package loader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func init() { retryDelay = time.Millisecond }

func TestEnsure_RetriesAServerError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("weights"))
	}))
	defer srv.Close()
	sum := sha256.Sum256([]byte("weights"))
	files := []File{{Name: "model.onnx", URL: srv.URL + "/model.onnx", SHA: hex.EncodeToString(sum[:])}}
	if err := Ensure(context.Background(), t.TempDir(), files, nil); err != nil {
		t.Fatalf("a 503 followed by a good answer must succeed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestEnsure_ChecksumMismatchIsNotRetriedNorKept(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte("tampered"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	files := []File{{Name: "model.onnx", URL: srv.URL + "/model.onnx", SHA: "00"}}
	if err := Ensure(context.Background(), dir, files, nil); err == nil {
		t.Fatal("a file with the wrong checksum must be refused")
	}
	if calls.Load() != 1 {
		t.Fatalf("a checksum mismatch was downloaded %d times, want once", calls.Load())
	}
	if _, err := os.Stat(filepath.Join(dir, "model.onnx")); !os.IsNotExist(err) {
		t.Fatal("a file with the wrong checksum must not stay on disk")
	}
}

func TestEnsure_AlteredFileOnDiskIsReplaced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("weights"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "model.onnx"), []byte("altered"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("weights"))
	files := []File{{Name: "model.onnx", URL: srv.URL + "/model.onnx", SHA: hex.EncodeToString(sum[:])}}
	if err := Ensure(context.Background(), dir, files, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "model.onnx")); string(b) != "weights" {
		t.Fatalf("file on disk = %q, want the verified download", b)
	}
}
