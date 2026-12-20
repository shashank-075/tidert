package routes

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
)

const contextLengthCode = "context_length_exceeded"

var contextLengthMarkers = []string{
	contextLengthCode,
	"maximum context length",
	"context window",
	"context length",
	"reduce the length of the messages",
	"token limit",
	"prompt is too long",
	"prompt too long",
	"maximum prompt length",
	"exceeds the maximum number of tokens",
	"exceed context limit",
	"input is too long for requested model",
	"too large for model with",
	"prompt exceeds max length",
	"range of input length should be",
}

// isContextLengthRefusal tells whether a provider refused a request because the conversation is longer than the model
// takes. Providers say it each in their own words.
func isContextLengthRefusal(bfErr *schemas.BifrostError, msg string) bool {
	if bfErr == nil {
		return false
	}
	if bfErr.Error != nil && bfErr.Error.Code != nil && *bfErr.Error.Code == contextLengthCode {
		return true
	}
	if bfErr.StatusCode != nil && *bfErr.StatusCode != http.StatusBadRequest && *bfErr.StatusCode != http.StatusRequestEntityTooLarge {
		return false
	}
	low := strings.ToLower(msg)
	for _, m := range contextLengthMarkers {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

// contextLengthError is the error OpenAI returns for a conversation that is too long, with the provider's own message.
func contextLengthError(msg string) map[string]any {
	return map[string]any{
		"message": msg,
		"type":    "invalid_request_error",
		"param":   "messages",
		"code":    contextLengthCode,
	}
}

func writeContextLengthExceeded(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": contextLengthError(msg)})
}
