//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The app names no vector store: the runtime's knowledge.vector serves it,
// and the embeddings worker starts by itself.
func TestKnowledge_IndexAFolderThenAnswerFromIt(t *testing.T) {
	dsn := os.Getenv("TIDE_E2E_PGVECTOR_DSN")
	if dsn == "" {
		t.Skip("TIDE_E2E_PGVECTOR_DSN is not set: a Postgres with the vector extension")
	}
	rt := startRuntimeWith(t, "knowledge:\n  vector:\n    type: postgres\n    dsn: \""+dsn+"\"\n")
	files := map[string]string{
		"pricing.md":    "# Pricing notes\n\nStarter: $29/month, 1 user. Team: $99/month, 5 users. Annual plans get 20% off. We do not offer free trials.\n",
		"onboarding.md": "# Onboarding flow\n\nSignup, email verification (the link expires in 24h), workspace creation, then invite teammates.\n",
		"refunds.md":    "# Refund policy\n\nFull refunds are issued within 30 days of purchase, no questions asked. After 30 days, refunds are pro-rated.\n",
	}
	rt.llm.setRules(
		rule{When: "create the base", Tool: "create_knowledge_base", Args: func(string) map[string]any { return map[string]any{"name": "docs"} }},
		rule{When: "index the folder", Tool: "ingest_directory", Args: func(string) map[string]any {
			return map[string]any{"knowledge_base": "docs", "path": "./rag-data", "extensions": []string{".md"}}
		}},
		rule{When: "refund", Tool: "query", Args: func(last string) map[string]any {
			return map[string]any{"knowledge_base": "docs", "query": last, "top_k": 1}
		}},
	)
	rt.install("rag-bot", "", "tools:\n  modules:\n    rag: {}\n  capabilities:\n    default_policy: auto\n")
	c := call{key: rt.key("rag-bot"), user: "ana"}

	send := func(path string, body map[string]any) map[string]any {
		t.Helper()
		code, out := rt.do(c, "POST", path, body)
		if code >= 300 {
			t.Fatalf("POST %s: %d %v", path, code, out)
		}
		return out
	}
	conv := send("/v1/conversations", map[string]any{"agent": "rag-bot", "message": "create the base", "wait": 60})
	id := str(conv["id"])
	workdirs, _ := filepath.Glob(filepath.Join(rt.home, ".tide", "workdirs", "rag-bot", "*", id))
	if len(workdirs) != 1 {
		t.Fatalf("the conversation's working directory: %v", workdirs)
	}
	docs := filepath.Join(workdirs[0], "rag-data")
	if err := os.MkdirAll(docs, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(docs, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if reply := lastContent(rt.messages(c, id)); !strings.HasPrefix(reply, "Done:") || strings.Contains(strings.ToLower(reply), "error") {
		t.Fatalf("create the knowledge base: %q", reply)
	}
	send("/v1/conversations/"+id+"/messages", map[string]any{"content": "index the folder", "wait": 100})
	if reply := lastContent(rt.messages(c, id)); !strings.Contains(reply, `"files": 3`) || strings.Contains(strings.ToLower(reply), "error") {
		t.Fatalf("index the folder: %q", reply)
	}
	send("/v1/conversations/"+id+"/messages", map[string]any{"content": "how long do I have to ask for a refund?", "wait": 60})
	reply := lastContent(rt.messages(c, id))
	if !strings.Contains(reply, "Full refunds are issued within 30 days") || !strings.Contains(reply, "refunds.md") {
		t.Fatalf("the answer does not come from refunds.md: %q", reply)
	}
}
