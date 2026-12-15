package truncation

import (
	"strings"
	"sync"

	"github.com/tiktoken-go/tokenizer"
)

var tiktokenCodecs sync.Map

func init() {
	tiktokenCodecFor(tokenizer.O200kBase)
	tiktokenCodecFor(tokenizer.Cl100kBase)
}

func tiktokenCodecFor(enc tokenizer.Encoding) (tokenizer.Codec, bool) {
	if v, ok := tiktokenCodecs.Load(enc); ok {
		return v.(tokenizer.Codec), true
	}
	built, err := tokenizer.Get(enc)
	if err != nil {
		return nil, false
	}
	v, _ := tiktokenCodecs.LoadOrStore(enc, built)
	return v.(tokenizer.Codec), true
}

func encodingFor(model string) (tokenizer.Encoding, bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	switch {
	case hasAnyPrefix(m, "gpt-4o", "chatgpt-4o", "gpt-4.1", "gpt-5", "o1", "o3", "o4"):
		return tokenizer.O200kBase, true
	case hasAnyPrefix(m, "gpt-4", "gpt-3.5", "gpt-35"):
		return tokenizer.Cl100kBase, true
	}
	return "", false
}

func hasAnyPrefix(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// TextTokens counts the tokens of text with the model's tokenizer when it is
// known, and estimates four characters per token otherwise.
func TextTokens(model, text string) int {
	if text == "" {
		return 0
	}
	if enc, ok := encodingFor(model); ok {
		if codec, ok := tiktokenCodecFor(enc); ok {
			if n, err := codec.Count(text); err == nil {
				return n
			}
		}
	}
	return (len(text) + 3) / 4
}
