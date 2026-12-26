package routes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEveryServerErrorLeavesItsCauseInTheLogs(t *testing.T) {
	notAnError := map[string]bool{
		"chat.go:stream_unsupported":      true,
		"responses.go:stream_unsupported": true,
		"admin_live.go:streaming":         true,
	}
	files, _ := filepath.Glob("*.go")
	var missing []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(src), "\n")
		for i, l := range lines {
			if !strings.Contains(l, "StatusInternalServerError") || !(strings.Contains(l, "writeJSON") || strings.Contains(l, "writeError")) {
				continue
			}
			before := strings.Join(lines[max(0, i-4):i], "\n")
			if strings.Contains(before, "log.") {
				continue
			}
			skip := false
			for k := range notAnError {
				file, word, _ := strings.Cut(k, ":")
				if f == file && strings.Contains(strings.Join(lines[i:min(len(lines), i+3)], "\n"), word) {
					skip = true
				}
			}
			if !skip {
				missing = append(missing, f+":"+itoa(i+1))
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("a 500 is answered without logging its cause at:\n%s", strings.Join(missing, "\n"))
	}
}
