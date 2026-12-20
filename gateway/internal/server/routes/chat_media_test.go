package routes

import (
	"encoding/json"
	"testing"

	schemas "github.com/maximhq/bifrost/core/schemas"
)

// TestConvertMessages_KeepsImagesAudioAndFiles: a photo sent to the model used
// to be dropped here, every part but text thrown away, so no agent ever saw an
// image and answered as if nothing had been sent.
func TestConvertMessages_KeepsImagesAudioAndFiles(t *testing.T) {
	raw := `{
		"model": "kimi-k2.7-code",
		"messages": [
			{"role": "system", "content": "Read the photos."},
			{"role": "user", "content": [
				{"type": "text", "text": "1 photo:"},
				{"type": "image_url", "image_url": {"url": "data:image/jpeg;base64,/9j/AAAA", "detail": "high"}},
				{"type": "input_audio", "input_audio": {"data": "UklGRg==", "format": "wav"}},
				{"type": "file", "file": {"file_data": "JVBERi0=", "filename": "tarifs.pdf"}},
				{"type": "image_url", "image_url": {}}
			]}
		]
	}`
	var req openAIChatRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil {
		t.Fatal(err)
	}
	check := func(msgs []schemas.ChatMessage, when string) {
		t.Helper()
		blocks := msgs[1].Content.ContentBlocks
		if len(blocks) != 4 {
			t.Fatalf("%s: text, image, audio and file reach the model, an empty image does not: %d blocks", when, len(blocks))
		}
		if blocks[1].Type != schemas.ChatContentBlockTypeImage || blocks[1].ImageURLStruct == nil ||
			blocks[1].ImageURLStruct.URL != "data:image/jpeg;base64,/9j/AAAA" || blocks[1].ImageURLStruct.Detail == nil || *blocks[1].ImageURLStruct.Detail != "high" {
			t.Fatalf("%s: the image keeps its data and detail: %+v", when, blocks[1])
		}
		if blocks[2].InputAudio == nil || blocks[2].InputAudio.Format == nil || *blocks[2].InputAudio.Format != "wav" {
			t.Fatalf("%s: the voice clip is kept: %+v", when, blocks[2])
		}
		if blocks[3].File == nil {
			t.Fatalf("%s: the file is kept: %+v", when, blocks[3])
		}
	}
	check(convertMessages(req.Messages), "as it came")
}
