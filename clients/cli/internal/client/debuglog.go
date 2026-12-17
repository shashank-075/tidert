package client

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

var (
	debugMu      sync.Mutex
	debugFile    *os.File
	debugInit    sync.Once
	debugEnabled bool
)

var (
	debugBearerRe = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/-]+=*`)
	debugTokenRe  = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{8,}|dk_[A-Za-z0-9_-]{8,}|ghp_[A-Za-z0-9]{12,}|github_pat_[A-Za-z0-9_]{12,})\b`)
	debugJSONRe   = regexp.MustCompile(`(?i)("(?:access_token|refresh_token|api_key|apikey|secret|password|token)"\s*:\s*")([^"]+)(")`)
	debugQueryRe  = regexp.MustCompile(`(?i)([?&](?:api[_-]?key|key|token|access_token|secret|password|sig)=)([^&\s"']+)`)
)

func redactDebugLine(s string) string {
	s = debugBearerRe.ReplaceAllString(s, "$1 [REDACTED]")
	s = debugTokenRe.ReplaceAllString(s, "[REDACTED]")
	s = debugJSONRe.ReplaceAllString(s, "${1}[REDACTED]${3}")
	s = debugQueryRe.ReplaceAllString(s, "${1}[REDACTED]")
	return s
}

func OpenSecureDebugLog(homeDir string) (*os.File, string, error) {
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil || homeDir == "" {
			return nil, "", fmt.Errorf("debuglog: user home unavailable")
		}
	}
	tideDir := filepath.Join(homeDir, ".tide")
	if err := os.MkdirAll(tideDir, 0o700); err != nil {
		return nil, "", err
	}
	logDir := filepath.Join(tideDir, "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, "", err
	}
	_ = os.Chmod(logDir, 0o700)
	path := filepath.Join(logDir, "cli-debug.log")
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return nil, "", fmt.Errorf("debuglog: refusing non-regular path %s", path)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, "", err
	}
	_ = f.Chmod(0o600)
	return f, path, nil
}

func initDebug() {
	debugEnabled = os.Getenv("TIDE_DEBUG") == "1"
	if !debugEnabled {
		return
	}
	f, _, err := OpenSecureDebugLog("")
	if err != nil {
		debugEnabled = false
		return
	}
	debugFile = f
	fmt.Fprintf(f, "\n=== tide-cli started at %s ===\n", time.Now().Format(time.RFC3339))
}

func Debugf(format string, args ...any) {
	debugInit.Do(initDebug)
	if !debugEnabled {
		return
	}
	debugMu.Lock()
	defer debugMu.Unlock()
	if debugFile == nil {
		return
	}
	ts := time.Now().Format("15:04:05.000")
	line := redactDebugLine(fmt.Sprintf(format, args...))
	fmt.Fprintf(debugFile, "[%s] %s", ts, line)
	if len(line) == 0 || line[len(line)-1] != '\n' {
		fmt.Fprint(debugFile, "\n")
	}
}
