package index

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func build(t *testing.T, path string, project int) []byte {
	t.Helper()
	w := Create(path)
	for f := range 40 {
		var text strings.Builder
		for line := range 200 {
			fmt.Fprintf(&text, "func project%dFile%dLine%d() {}\n", project, f, line*project)
		}
		w.Add(fmt.Sprintf("p%d/f%d.go", project, f), strings.NewReader(text.String()))
	}
	w.Flush()
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	}
	return got
}

// Two sessions index their folders at the same moment: each gets the index it would get alone.
func TestIndexesBuiltTogetherAreTheOnesBuiltAlone(t *testing.T) {
	const projects = 4
	dir := t.TempDir()
	alone := make([][]byte, projects)
	for p := range projects {
		alone[p] = build(t, filepath.Join(dir, fmt.Sprintf("alone%d", p)), p+1)
	}
	var wg sync.WaitGroup
	for p := range projects {
		wg.Go(func() {
			if got := build(t, filepath.Join(dir, fmt.Sprintf("together%d", p)), p+1); !bytes.Equal(got, alone[p]) {
				t.Errorf("project %d: the index differs when others are built at the same time", p+1)
			}
		})
	}
	wg.Wait()
}
