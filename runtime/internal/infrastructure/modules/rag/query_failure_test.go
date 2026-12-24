package rag

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestQueryKnowledgeBases_AnUnreachableBackendIsNotAnEmptyResult(t *testing.T) {
	down := func(context.Context, string, string, int) ([]SearchHit, error) {
		return nil, errors.New("rag/qdrant: connection refused")
	}
	_, _, err := queryKnowledgeBases(context.Background(), down, []string{"default"}, "hooks", 3)
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("err = %v, want the backend's error", err)
	}

	partial := func(_ context.Context, kb, _ string, _ int) ([]SearchHit, error) {
		if kb == "b" {
			return nil, errors.New("collection b not found")
		}
		return []SearchHit{{Document: Document{Text: "hooks fire on events"}}}, nil
	}
	hits, failed, err := queryKnowledgeBases(context.Background(), partial, []string{"a", "b"}, "hooks", 3)
	if err != nil || len(hits) != 1 || failed["b"] == "" {
		t.Fatalf("hits=%d failed=%v err=%v, want a's hit and b reported", len(hits), failed, err)
	}
}

func TestIngestDirectory_AMissingFolderIsReported(t *testing.T) {
	_, err := ingestDirRoot(t.TempDir()+"/nope", "./nope")
	if err == nil || !strings.Contains(err.Error(), `"./nope" not found`) {
		t.Fatalf("err = %v, want the missing folder named", err)
	}
}
