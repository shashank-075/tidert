package truncation

import "strings"

// closedFamilies are the models whose maker publishes no tokenizer: only their provider can count their tokens.
var closedFamilies = []string{"claude", "gemini", "grok", "amazon/nova", "nova-pro", "nova-lite", "nova-micro", "nova-premier"}

// ExactTokens is the number of tokens of text for model, counted with the model's own tokenizer. ok is false when the
// model's maker publishes no tokenizer or the engine does not know it: no count is then given, never a neighbour's.
func ExactTokens(model, text string) (int, bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return 0, false
	}
	m := strings.ToLower(model)
	for _, f := range closedFamilies {
		if strings.Contains(m, f) {
			return 0, false
		}
	}
	if text == "" {
		return 0, true
	}
	return engineCount(text, model)
}
