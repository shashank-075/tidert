package runtime

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/llm"
	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func boolPtr(b bool) *bool { return &b }

func imgMsg(n int) llm.ChatMessage {
	parts := make([]llm.ContentPart, 0, n)
	for i := 0; i < n; i++ {
		parts = append(parts, llm.ContentPart{Type: llm.ContentTypeImage, URL: "img"})
	}
	parts = append(parts, llm.ContentPart{Type: llm.ContentTypeText, Text: "hi"})
	return llm.ChatMessage{Role: "user", Parts: parts}
}

func countImages(msgs []llm.ChatMessage) int {
	n := 0
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Type == llm.ContentTypeImage {
				n++
			}
		}
	}
	return n
}

// Reproduces the finding that vision/image_detail/max_images_per_turn were
// compiled and validated but never read anywhere in the runtime - a form
// checkbox with zero effect, same shape as the credential-ref bug. Vision
// defaults to true (unset) so this doesn't silently change behavior for
// every app that never touched the field.
func TestApplyImagePolicy_VisionFalseStripsImages(t *testing.T) {
	msgs := []llm.ChatMessage{imgMsg(2)}
	applyImagePolicy(msgs, schema.Brain{Vision: boolPtr(false)})
	if got := countImages(msgs); got != 0 {
		t.Errorf("images remaining = %d, want 0 (vision:false must strip them)", got)
	}
}

func TestApplyImagePolicy_VisionUnsetKeepsImages(t *testing.T) {
	msgs := []llm.ChatMessage{imgMsg(2)}
	applyImagePolicy(msgs, schema.Brain{})
	if got := countImages(msgs); got != 2 {
		t.Errorf("images remaining = %d, want 2 (unset vision must not change existing behavior)", got)
	}
}

func TestApplyImagePolicy_MaxImagesPerTurnCaps(t *testing.T) {
	msgs := []llm.ChatMessage{imgMsg(5)}
	applyImagePolicy(msgs, schema.Brain{MaxImagesPerTurn: 2})
	if got := countImages(msgs); got != 2 {
		t.Errorf("images remaining = %d, want 2 (max_images_per_turn: 2 must cap)", got)
	}
}

func TestApplyImagePolicy_TheCapKeepsTheNewestImages(t *testing.T) {
	old := llm.ChatMessage{Role: "user", Parts: []llm.ContentPart{{Type: llm.ContentTypeImage, URL: "old"}}}
	recent := llm.ChatMessage{Role: "user", Parts: []llm.ContentPart{{Type: llm.ContentTypeImage, URL: "new"}}}
	msgs := []llm.ChatMessage{old, recent}
	applyImagePolicy(msgs, schema.Brain{MaxImagesPerTurn: 1})
	if len(msgs[1].Parts) != 1 || msgs[1].Parts[0].URL != "new" || len(msgs[0].Parts) != 0 {
		t.Fatalf("the photo just sent stays, the old one goes: %+v", msgs)
	}
}

func TestKeepRecentImages_OldPhotosLeaveAPointerToTheirFileInAttachments(t *testing.T) {
	photo := func(hash, name string) sessionstore.BlobRef {
		return sessionstore.BlobRef{Hash: hash, Mime: "image/jpeg", Name: name}
	}
	msgs := []sessionstore.Message{
		{Role: "user", Content: "mes produits", Attachments: []sessionstore.BlobRef{photo("h1", "the.jpg"), photo("h2", "riz.jpg"), {Hash: "h9", Mime: "application/pdf", Name: "prix.pdf"}}},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "et celle-ci", Attachments: []sessionstore.BlobRef{photo("h3", "savon.jpg")}},
	}
	names := map[string]string{"h1": "the.jpg", "h2": "riz.jpg", "h3": "savon.jpg"}
	out := keepRecentImages(msgs, 2, names, true)

	if len(out[2].Attachments) != 1 || out[2].Attachments[0].Hash != "h3" {
		t.Fatalf("the newest photo is sent: %+v", out[2])
	}
	if len(out[0].Attachments) != 2 || out[0].Attachments[0].Hash != "h2" || out[0].Attachments[1].Hash != "h9" {
		t.Fatalf("the next newest photo and the file stay, the oldest photo goes: %+v", out[0].Attachments)
	}
	if !strings.Contains(out[0].Content, "attachments/the.jpg") || !strings.Contains(out[0].Content, "mes produits") {
		t.Fatalf("the agent is told where the old photo is: %q", out[0].Content)
	}
	if len(msgs[0].Attachments) != 3 || strings.Contains(msgs[0].Content, "attachments/") {
		t.Fatal("the conversation itself is never changed")
	}
	if got := keepRecentImages(msgs, 0, names, true); len(got[0].Attachments) != 3 {
		t.Fatal("without a cap every photo stays, as before")
	}
	bare := keepRecentImages(msgs, 2, names, false)
	if strings.Contains(bare[0].Content, "attachments/") || strings.Contains(bare[0].Content, "image tools") || !strings.Contains(bare[0].Content, "the.jpg") {
		t.Fatalf("without a workspace there is no file to open, only the photo's name: %q", bare[0].Content)
	}
}

func TestApplyImagePolicy_ImageDetailAppliedPerImage(t *testing.T) {
	msgs := []llm.ChatMessage{imgMsg(1)}
	applyImagePolicy(msgs, schema.Brain{ImageDetail: "low"})
	if msgs[0].Parts[0].Detail != "low" {
		t.Errorf("Detail = %q, want %q", msgs[0].Parts[0].Detail, "low")
	}
}
