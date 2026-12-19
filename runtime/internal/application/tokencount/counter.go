// Package tokencount counts tokens. Every model whose tokenizer is public is counted in the process, exactly, by one
// engine; the others are counted by their provider's own count endpoint.
package tokencount

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// closedFamilies are the models whose maker publishes no tokenizer. The engine answers for them with a neighbour's
// vocabulary, so its count is close but is never presented as exact.
var closedFamilies = []string{"claude", "gemini", "grok", "amazon/nova", "nova-pro", "nova-lite", "nova-micro", "nova-premier"}

// nearestModel names the vocabulary used for the size of a text when the model is unknown to the engine.
const nearestModel = "openai/gpt-4o"

func closed(model string) bool {
	m := strings.ToLower(model)
	for _, f := range closedFamilies {
		if strings.Contains(m, f) {
			return true
		}
	}
	return false
}

// OfflineExactCount is the number of tokens of text for model, counted in the process. ok is false when the model has no
// public tokenizer, or when the engine does not know it: the count then belongs to its provider.
func OfflineExactCount(text, model string) (int, bool) {
	model = strings.TrimSpace(model)
	if model == "" || closed(model) {
		return 0, false
	}
	return engineCount(text, model)
}

// NearestCount is the exact count when there is one, and otherwise the count of the closest vocabulary the engine has. It
// is what a budget uses for a model only its provider can count, until the provider has answered.
func NearestCount(text, model string) int {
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
	return withoutEngine(text)
}

// Prefix is the longest beginning of text that holds at most limit tokens, cut between two characters.
func Prefix(text, model string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(text) <= limit {
		return text
	}
	lo := 0
	hi := min(len(text), max(limit*6, 64))
	for hi < len(text) && NearestCount(text[:runeStart(text, hi)], model) <= limit {
		lo = hi
		if hi > len(text)/2 {
			hi = len(text)
		} else {
			hi *= 2
		}
	}
	if hi == len(text) && NearestCount(text, model) <= limit {
		return text
	}
	end := lo + sort.Search(hi-lo, func(d int) bool {
		return NearestCount(text[:runeStart(text, lo+d)], model) > limit
	})
	return text[:runeStart(text, max(end-1, 0))]
}

// Suffix is the longest end of text that holds at most limit tokens, cut between two characters.
func Suffix(text, model string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(text) <= limit {
		return text
	}
	okStart := len(text)
	span := min(len(text), max(limit*6, 64))
	for span < len(text) && NearestCount(text[runeEnd(text, len(text)-span):], model) <= limit {
		okStart = len(text) - span
		if span > len(text)/2 {
			span = len(text)
		} else {
			span *= 2
		}
	}
	if span == len(text) && NearestCount(text, model) <= limit {
		return text
	}
	lo := len(text) - span
	hi := okStart
	start := lo + sort.Search(hi-lo, func(d int) bool {
		return NearestCount(text[runeEnd(text, lo+d):], model) <= limit
	})
	return text[runeEnd(text, start):]
}

func runeStart(s string, i int) int {
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func runeEnd(s string, i int) int {
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}
