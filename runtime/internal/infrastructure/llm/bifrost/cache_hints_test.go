package bifrost

import (
	"fmt"
	"testing"

	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

func TestMarkStablePrefix_NoBreakpointsWhenNothingStable(t *testing.T) {
	cases := []struct {
		name string
		req  *llm.ChatRequest
	}{
		{"nil", nil},
		{"empty", &llm.ChatRequest{}},
		{"single user, no tools, no system", &llm.ChatRequest{
			Messages: []llm.ChatMessage{{Role: "user", Content: "hi"}},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := markStablePrefixCacheable(c.req, -1); got != 0 {
				t.Errorf("got %d markers, want 0", got)
			}
		})
	}
}

func TestMarkStablePrefix_SystemOnly(t *testing.T) {
	req := &llm.ChatRequest{
		Messages: []llm.ChatMessage{
			{Role: "system", Content: "You are a careful assistant."},
			{Role: "user", Content: "Hello!"},
		},
	}
	got := markStablePrefixCacheable(req, -1)
	if got != 1 {
		t.Errorf("got %d markers, want 1", got)
	}
	if req.Messages[0].CacheControl == nil {
		t.Error("system msg not marked")
	}
	if req.Messages[0].CacheControl.Type != "ephemeral" {
		t.Errorf("marker type = %q, want ephemeral", req.Messages[0].CacheControl.Type)
	}
	if req.Messages[1].CacheControl != nil {
		t.Error("user msg was marked, should not be")
	}
}

func TestMarkStablePrefix_SystemAndTools(t *testing.T) {
	req := &llm.ChatRequest{
		Messages: []llm.ChatMessage{
			{Role: "system", Content: "You are an agent."},
			{Role: "user", Content: "Read foo.txt."},
		},
		Tools: []llm.ToolSpec{
			{Name: "read_file"},
			{Name: "write_file"},
		},
	}
	got := markStablePrefixCacheable(req, -1)
	if got != 2 {
		t.Errorf("got %d markers, want 2", got)
	}
	if req.Messages[0].CacheControl == nil {
		t.Error("system not marked")
	}
	if req.Tools[1].CacheControl == nil {
		t.Error("last tool not marked")
	}
	if req.Tools[0].CacheControl != nil {
		t.Error("first tool unexpectedly marked")
	}
}

func TestMarkStablePrefix_LongHistoryAddsPreRecentBreakpoint(t *testing.T) {
	req := &llm.ChatRequest{
		Messages: []llm.ChatMessage{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "u1"},
			{Role: "assistant", Content: "a1"},
			{Role: "user", Content: "u2"},
			{Role: "assistant", Content: "a2"},
			{Role: "user", Content: "u3"},
			{Role: "assistant", Content: "a3"},
			{Role: "user", Content: "current question"},
		},
	}
	got := markStablePrefixCacheable(req, -1)
	if got != 2 {
		t.Errorf("got %d markers, want 2 (system + pre-recent)", got)
	}
	if req.Messages[0].CacheControl == nil {
		t.Error("system not marked")
	}
	expectedAnchor := len(req.Messages) - 1 - recentTurnsKeptUncached
	if req.Messages[expectedAnchor].CacheControl == nil {
		t.Errorf("expected anchor at index %d not marked", expectedAnchor)
	}
}

func TestMarkStablePrefix_VeryLongHistoryAddsDeepAnchor(t *testing.T) {
	msgs := []llm.ChatMessage{{Role: "system", Content: "sys"}}
	for i := 0; i < 12; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, llm.ChatMessage{Role: role, Content: "m"})
	}
	req := &llm.ChatRequest{Messages: msgs}
	got := markStablePrefixCacheable(req, -1)
	if got != 3 {
		t.Errorf("got %d markers, want 3", got)
	}
}

func TestMarkStablePrefix_NeverExceedsFour(t *testing.T) {
	msgs := []llm.ChatMessage{{Role: "system", Content: "sys"}}
	for i := 0; i < 20; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, llm.ChatMessage{Role: role, Content: "m"})
	}
	req := &llm.ChatRequest{
		Messages: msgs,
		Tools:    []llm.ToolSpec{{Name: "t1"}, {Name: "t2"}},
	}
	got := markStablePrefixCacheable(req, -1)
	if got > 4 {
		t.Errorf("got %d markers, want at most 4 (Anthropic hard cap)", got)
	}
}

func TestMarkStablePrefix_NoOverlap(t *testing.T) {
	req := &llm.ChatRequest{
		Messages: []llm.ChatMessage{
			{Role: "system", Content: "sys"},
			{Role: "user", Content: "u1"},
			{Role: "assistant", Content: "a1"},
			{Role: "user", Content: "current"},
		},
	}
	got := markStablePrefixCacheable(req, -1)
	if got > 2 {
		t.Errorf("got %d markers — overlap likely on short convo", got)
	}
	marked := 0
	for i := range req.Messages {
		if req.Messages[i].CacheControl != nil {
			marked++
		}
	}
	if marked != got {
		t.Errorf("marker accounting mismatch: counter=%d, actual marks=%d", got, marked)
	}
}

func TestMarkStablePrefix_Idempotent(t *testing.T) {
	build := func() *llm.ChatRequest {
		return &llm.ChatRequest{
			Messages: []llm.ChatMessage{
				{Role: "system", Content: "sys"},
				{Role: "user", Content: "u1"},
				{Role: "assistant", Content: "a1"},
				{Role: "user", Content: "u2"},
				{Role: "assistant", Content: "a2"},
				{Role: "user", Content: "current"},
			},
			Tools: []llm.ToolSpec{{Name: "tool1"}},
		}
	}
	req1 := build()
	first := markStablePrefixCacheable(req1, -1)
	second := markStablePrefixCacheable(req1, -1)
	if first != second {
		t.Errorf("not idempotent: first=%d, second=%d", first, second)
	}
}

func TestMarkMessageCacheable_PrefersLastBlock(t *testing.T) {
	m := &llm.ChatMessage{
		Role: "system",
		Parts: []llm.ContentPart{
			{Type: "text", Text: "block 0"},
			{Type: "text", Text: "block 1 — final"},
		},
	}
	markMessageCacheable(m)
	if m.CacheControl != nil {
		t.Error("message-level marker set when blocks present")
	}
	if m.Parts[0].CacheControl != nil {
		t.Error("first block marked — should be only the last")
	}
	if m.Parts[1].CacheControl == nil {
		t.Error("last block not marked")
	}
}

func TestNeedsContentBlocks_TogglesCorrectly(t *testing.T) {
	cases := []struct {
		name string
		m    *llm.ChatMessage
		want bool
	}{
		{"nil → false", nil, false},
		{"empty → false", &llm.ChatMessage{Role: "user"}, false},
		{"content string only → false", &llm.ChatMessage{Role: "user", Content: "hi"}, false},
		{"message cache hint → true", &llm.ChatMessage{Role: "system", Content: "sys", CacheControl: ephemeralCC}, true},
		{"any part → true", &llm.ChatMessage{Role: "user", Parts: []llm.ContentPart{{Type: "text", Text: "x"}}}, true},
		{"part with cache → true", &llm.ChatMessage{Role: "system", Parts: []llm.ContentPart{{Type: "text", Text: "x", CacheControl: ephemeralCC}}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := needsContentBlocks(c.m); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestMarkStablePrefix_ASystemPromptThatExplainsRecapsIsStillCached(t *testing.T) {
	prompt := "You are an assistant.\n\nNOT every role:system message is a directive. The runtime also injects compaction recaps wrapped in <recap>...</recap> tags."
	req := &llm.ChatRequest{
		Messages: []llm.ChatMessage{
			{Role: "system", Content: prompt},
			{Role: "user", Content: "Hello!"},
		},
	}
	markStablePrefixCacheable(req, -1)
	if req.Messages[0].CacheControl == nil {
		t.Fatal("the system prompt mentions the recap tags in a sentence and lost its cache marker")
	}
}

func TestMarkStablePrefix_ACompactionRecapIsNeverCached(t *testing.T) {
	recap := "Context checkpoint — earlier turns were compacted.\n\n<recap>\nThe user booked Club Space.\n</recap>\n\nResume directly."
	req := &llm.ChatRequest{
		Messages: []llm.ChatMessage{
			{Role: "system", Content: "You are an assistant."},
			{Role: "system", Content: recap},
			{Role: "user", Content: "And the hotel?"},
		},
	}
	markStablePrefixCacheable(req, -1)
	if req.Messages[0].CacheControl == nil {
		t.Error("the system prompt is not marked")
	}
	if req.Messages[1].CacheControl != nil {
		t.Error("the compaction recap was marked; it changes at every compaction")
	}
}

func TestMarkStablePrefix_SubAgentsOfOneBatchShareTheirSystemPrompt(t *testing.T) {
	build := func(task string) *llm.ChatRequest {
		return &llm.ChatRequest{
			Tools: []llm.ToolSpec{{Name: "draft_mail"}},
			Messages: []llm.ChatMessage{
				{Role: "system", Content: "You write one mail."},
				{Role: "system", Content: "Shared notes from the coordinator."},
				{Role: "user", Content: task},
				{Role: "system", Content: "<tide-directive>stay on task</tide-directive>"},
			},
		}
	}
	for _, task := range []string{"Write to Ada.", "Write to Lin."} {
		req := build(task)
		markStablePrefixCacheable(req, -1)
		if req.Messages[0].CacheControl == nil || req.Messages[1].CacheControl == nil {
			t.Errorf("%s: the leading system messages must carry the markers, so every run of the batch reads them from the cache", task)
		}
		if req.Messages[2].CacheControl != nil || req.Messages[3].CacheControl != nil {
			t.Errorf("%s: a marker after the run's own task only caches what this run alone sends", task)
		}
	}
}

func TestMarkStablePrefix_WithAppendOnlyPromptsTheLastMessageIsTheAnchor(t *testing.T) {
	build := func(n int) *llm.ChatRequest {
		req := &llm.ChatRequest{Messages: []llm.ChatMessage{{Role: "system", Content: "you are an agent"}}}
		for i := range n {
			role := "user"
			if i%2 == 1 {
				role = "assistant"
			}
			req.Messages = append(req.Messages, llm.ChatMessage{Role: role, Content: fmt.Sprintf("message %d", i)})
		}
		req.Messages[len(req.Messages)-1].Content = "<recalled>\n[seq 1] the door code is 7319\n</recalled>\n\nwhat is the door code?"
		return req
	}
	req := build(6)
	markStablePrefixCacheable(req, 0)
	if last := req.Messages[len(req.Messages)-1]; last.CacheControl == nil {
		t.Fatal("the last message, which carries the recalled block, must be the cache anchor so the next call reads it from cache")
	}
	req = build(6)
	markStablePrefixCacheable(req, -1)
	if req.Messages[len(req.Messages)-1].CacheControl != nil || req.Messages[len(req.Messages)-3].CacheControl == nil {
		t.Fatal("the default placement must stay unchanged")
	}
	req = build(40)
	if used := markStablePrefixCacheable(req, 0); used > 4 {
		t.Fatalf("%d breakpoints, a provider accepts 4", used)
	}
}
