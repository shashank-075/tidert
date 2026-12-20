package truncation

import "strings"

// nearestModel names the vocabulary used for a model the engine does not know.
const nearestModel = "openai/gpt-4o"

// TextTokens counts the tokens of text with the model's own tokenizer, or with the closest one for a model whose maker
// publishes none.
func TextTokens(model, text string) int {
	if text == "" {
		return 0
	}
	if model = strings.TrimSpace(model); model != "" {
		if n, ok := engineCount(text, model); ok {
			return n
		}
	}
	if n, ok := engineCount(text, nearestModel); ok {
		return n
	}
	return (len(text) + 3) / 4
}
