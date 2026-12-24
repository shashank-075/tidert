package runtime

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/pkg/harness/schema"
	"github.com/tidert/tidert/runtime/pkg/harness/sessionstore"
)

func TestKeepRecentImages_AnImageCarriedTwiceCountsOnce(t *testing.T) {
	var atts []sessionstore.BlobRef
	parts := []sessionstore.MessagePart{{Type: sessionstore.PartTypeText, Text: "What colour?"}}
	names := map[string]string{}
	for _, h := range []string{"h0", "h1", "h2"} {
		ref := sessionstore.BlobRef{Hash: h, Mime: "image/png", Name: h + ".png"}
		atts = append(atts, ref)
		r := ref
		parts = append(parts, sessionstore.MessagePart{Type: sessionstore.PartTypeImage, Blob: &r})
		names[h] = h + ".png"
	}
	msgs := []sessionstore.Message{{Role: "user", Content: "What colour?", Attachments: atts, Parts: parts}}

	out := keepRecentImages(msgs, 2, names, true)

	var sent []string
	var note string
	for _, p := range out[0].Parts {
		if p.Type == sessionstore.PartTypeImage {
			sent = append(sent, p.Blob.Hash)
		} else {
			note = p.Text
		}
	}
	if strings.Join(sent, ",") != "h1,h2" {
		t.Fatalf("images sent = %v, want the two newest", sent)
	}
	if len(out[0].Attachments) != 2 {
		t.Fatalf("attachments kept = %d, want 2", len(out[0].Attachments))
	}
	if strings.Count(note, "h0.png") != 1 || strings.Contains(note, "h1.png") {
		t.Fatalf("the note names the dropped image once: %q", note)
	}
}

func TestViewMessages_VisionOffLeavesNoNoteAboutHiddenPhotos(t *testing.T) {
	ref := sessionstore.BlobRef{Hash: "h0", Mime: "image/png", Name: "h0.png"}
	snap := sessionstore.SessionSnapshot{Messages: []sessionstore.Message{
		{Role: "user", Content: "What colour?", Attachments: []sessionstore.BlobRef{ref, {Hash: "h1", Mime: "image/png", Name: "h1.png"}}},
	}}
	off := false
	view := (&Engine{}).viewMessages(snap, schema.Brain{Vision: &off, MaxImagesPerTurn: 1}, 0)
	if strings.Contains(view[0].Content, "not shown again") {
		t.Fatalf("with vision off no photo is sent, so none is announced as an earlier one: %q", view[0].Content)
	}
}
