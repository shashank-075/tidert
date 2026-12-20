package loader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const maxModelBytes = 4 << 30

var httpClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: 5 * time.Second,
	},
}

type File struct {
	Name string
	URL  string
	SHA  string
}

const DefaultModel = "paraphrase-multilingual-MiniLM-L12-v2"

func DefaultFiles() []File {
	return Files("model.onnx")
}

func Files(modelFile string) []File {
	st := "https://huggingface.co/sentence-transformers/" + DefaultModel + "/resolve/main"
	modelURL := st + "/onnx/" + modelFile
	if modelFile == "model_quantized.onnx" {
		modelURL = "https://huggingface.co/Xenova/" + DefaultModel + "/resolve/main/onnx/model_quantized.onnx"
	}
	return []File{
		{Name: modelFile, URL: modelURL, SHA: ""},
		{Name: "tokenizer.json", URL: st + "/tokenizer.json", SHA: ""},
	}
}

func Ensure(ctx context.Context, modelDir string, files []File, log Logger) error {
	if modelDir == "" {
		return errors.New("loader: modelDir required")
	}
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		return fmt.Errorf("loader: mkdir: %w", err)
	}
	for _, f := range files {
		target := filepath.Join(modelDir, f.Name)
		if ok, _ := verify(target, f.SHA); ok {
			if log != nil {
				log.Info("loader: file ready",
					"file", f.Name, "path", target)
			}
			continue
		}
		if err := downloadWithRetry(ctx, target, f, log); err != nil {
			return fmt.Errorf("loader: %s: %w", f.Name, err)
		}
	}
	return nil
}

type Logger interface {
	Info(msg string, args ...any)
	Warn(msg string, args ...any)
}

func verify(path, sha string) (bool, error) {
	st, err := os.Stat(path)
	if err != nil || st.Size() == 0 {
		return false, err
	}
	if sha == "" {
		return true, nil
	}
	got, err := sha256File(path)
	if err != nil {
		return false, err
	}
	return got == sha, nil
}

// downloadAttempts and retryDelay bound how often a failed download is tried again: a network cut or a 5xx is often
// gone a few seconds later, a checksum mismatch or a 4xx is not and fails at once.
const downloadAttempts = 3

var retryDelay = 2 * time.Second

func downloadWithRetry(ctx context.Context, target string, f File, log Logger) error {
	var err error
	for attempt := 1; attempt <= downloadAttempts; attempt++ {
		if err = download(ctx, target, f, log); err == nil || !retryable(err) {
			return err
		}
		if attempt == downloadAttempts {
			break
		}
		if log != nil {
			log.Warn("loader: download failed, retrying", "file", f.Name, "attempt", attempt, "err", err.Error())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(retryDelay * time.Duration(attempt)):
		}
	}
	return err
}

type permanentError struct{ error }

func retryable(err error) bool {
	var p permanentError
	return !errors.As(err, &p)
}

func download(ctx context.Context, target string, f File, log Logger) error {
	if log != nil {
		log.Info("loader: downloading", "url", f.URL, "to", target)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", f.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "tide-worker-embeddings/1.0")

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		err := fmt.Errorf("HTTP %d from %s", resp.StatusCode, f.URL)
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 408 && resp.StatusCode != 429 {
			return permanentError{err}
		}
		return err
	}

	if resp.ContentLength > maxModelBytes {
		return permanentError{fmt.Errorf("refusing download : Content-Length %d exceeds max %d", resp.ContentLength, maxModelBytes)}
	}

	tmp, err := os.CreateTemp(filepath.Dir(target), "."+f.Name+".tmp.*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	n, err := io.Copy(tmp, io.LimitReader(resp.Body, maxModelBytes+1))
	if err != nil {
		_ = tmp.Close()
		return err
	}
	if n > maxModelBytes {
		_ = tmp.Close()
		return fmt.Errorf("download exceeded max %d bytes", maxModelBytes)
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	if f.SHA != "" {
		got, err := sha256File(tmpPath)
		if err != nil {
			return err
		}
		if got != f.SHA {
			return permanentError{fmt.Errorf("sha256 mismatch for %s: got %s, want %s", f.URL, got, f.SHA)}
		}
	}

	return os.Rename(tmpPath, target)
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
