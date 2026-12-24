package adapter

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/docextract"
	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
	"github.com/tidert/tidert/runtime/internal/infrastructure/llm"
)

type readsInvoice struct{}

func (readsInvoice) OCR(context.Context, string, []byte) (string, error) {
	return "INVOICE 42 TOTAL 190 EUR", nil
}

func TestLoadBinaryPart_AnImageStaysTheSameFromOneTurnToTheNext(t *testing.T) {
	docextract.SetOCR(readsInvoice{})
	t.Cleanup(func() { docextract.SetOCR(nil) })

	img := sessionstore.MessagePart{Type: sessionstore.PartTypeImage, Blob: &sessionstore.BlobRef{Hash: "img-ocr-stable", Mime: "image/png"}}
	opts := bytesOpts([]byte{0x89, 0x50, 0x4e, 0x47, 0x0d})
	opts.ExtractDoc = docextract.ExtractNow

	first, _ := loadBinaryPart(context.Background(), img, opts)
	if first.Type != llm.ContentTypeImage {
		t.Fatalf("turn 1: %q", first.Type)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, done := docextract.CachedExtract("img-ocr-stable", "image/png", nil); done {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	for turn := 2; turn <= 3; turn++ {
		again, _ := loadBinaryPart(context.Background(), img, opts)
		if again.Type != llm.ContentTypeImage {
			t.Fatalf("turn %d: the image became %q %q; the history changed and the prompt cache with it", turn, again.Type, again.Text)
		}
	}

	opts.ImageToText = docextract.OCRNow
	blind, _ := loadBinaryPart(context.Background(), sessionstore.MessagePart{Type: sessionstore.PartTypeImage, Blob: &sessionstore.BlobRef{Hash: "img-ocr-blind", Mime: "image/png"}}, opts)
	if blind.Type != llm.ContentTypeText || !strings.Contains(blind.Text, "INVOICE 42") {
		t.Fatalf("a model that cannot see reads the image's text from the first turn: %q %q", blind.Type, blind.Text)
	}
}

func TestLoadBinaryPart_AFileItCannotShowPointsToTheWorkspaceOnlyWhenThereIsOne(t *testing.T) {
	zip := sessionstore.MessagePart{Type: sessionstore.PartTypeFile, Blob: &sessionstore.BlobRef{Hash: "z", Mime: "application/zip", Name: "photos.zip"}}
	opts := bytesOpts([]byte("PK\x03\x04"))
	with, _ := loadBinaryPart(context.Background(), zip, opts)
	if !strings.Contains(with.Text, "attachments/photos.zip") {
		t.Fatalf("with a workspace: %q", with.Text)
	}
	opts.NoWorkdir = true
	without, _ := loadBinaryPart(context.Background(), zip, opts)
	if strings.Contains(without.Text, "attachments/") || !strings.Contains(without.Text, "photos.zip") {
		t.Fatalf("without a workspace the agent is not sent to a file that does not exist: %q", without.Text)
	}
}
