package routes

import (
	"encoding/json"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

const pictureURL = "data:image/png;base64,iVBORw0KGgo="

type adaptedChoice struct {
	Message adaptedMessage `json:"message"`
	Delta   adaptedMessage `json:"delta"`
}

type adaptedMessage struct {
	Images []struct {
		Type     string `json:"type"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	} `json:"images"`
}

func adapted(t *testing.T, out any) adaptedChoice {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Choices []adaptedChoice `json:"choices"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Choices) != 1 {
		t.Fatalf("got %d choices, want 1", len(body.Choices))
	}
	return body.Choices[0]
}

func wantPicture(t *testing.T, m adaptedMessage) {
	t.Helper()
	if len(m.Images) != 1 || m.Images[0].Type != "image_url" || m.Images[0].ImageURL.URL != pictureURL {
		t.Fatalf("images = %+v, want the picture the model drew", m.Images)
	}
}

// A picture the model draws comes in message.images, not in content. The
// client paid for it, so it must reach the client.
func TestBifrostToLiteLLM_KeepsGeneratedImages(t *testing.T) {
	var bf schemas.BifrostChatResponse
	if err := json.Unmarshal([]byte(`{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"",
		"images":[{"type":"image_url","image_url":{"url":"`+pictureURL+`"}}]}}]}`), &bf); err != nil {
		t.Fatal(err)
	}
	wantPicture(t, adapted(t, bifrostToLiteLLM(&bf)).Message)
}

func imageChunk() *schemas.BifrostStreamChunk {
	return &schemas.BifrostStreamChunk{BifrostChatResponse: &schemas.BifrostChatResponse{
		Choices: []schemas.BifrostResponseChoice{{ChatStreamResponseChoice: &schemas.ChatStreamResponseChoice{
			Delta: &schemas.ChatStreamResponseChoiceDelta{Images: []schemas.ChatAssistantMessageImage{
				{Type: "image_url", ImageURL: schemas.ChatInputImage{URL: pictureURL}},
			}},
		}}},
	}}
}

func TestBifrostStreamChunkToLiteLLM_KeepsGeneratedImages(t *testing.T) {
	wantPicture(t, adapted(t, bifrostStreamChunkToLiteLLM(imageChunk(), "chatcmpl-test")).Delta)
}

func TestPopulateLiteLLMStreamChunk_KeepsGeneratedImages(t *testing.T) {
	var out liteLLMStreamChunk
	populateLiteLLMStreamChunk(&out, imageChunk(), "chatcmpl-test")
	wantPicture(t, adapted(t, &out).Delta)
}
