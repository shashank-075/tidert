//go:build cgo && (linux || darwin) && (amd64 || arm64)

package tokencount

import (
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// The expected counts come from each maker's own published tokenizer.
func TestOfflineExactCount_MatchesTheOfficialTokenizers(t *testing.T) {
	rows := strings.Repeat(`{"deal_id":"af4a1d7c","fee":2500,"venue":"Metro Dance Club","date":"2027-02-20","contact":"booking@example.com"} `, 200)
	for _, tc := range []struct {
		model, text string
		want        int
	}{
		{"deepseek-v4.1-flash", rows, 8001},
		{"deepseek/deepseek-v4.1-flash", rows, 8001},
		{"deepseek-ai/DeepSeek-V4.1-Flash", rows, 8001},
		{"qwen-4-max", rows, 8801},
		{"glm-5", rows, 7601},
		{"mimo-v2", rows, 8801},
		{"qwen-4-max", "'Documents", 3},
		{"glm-5", "'SELECT", 3},
		{"mimo-v2", "'Version", 4},
		{"gpt-4o", "hello world", 2},
		{"gpt-5", "", 0},
	} {
		if n, ok := OfflineExactCount(tc.text, tc.model); !ok || n != tc.want {
			t.Errorf("%s: %d tokens (exact %v), want %d", tc.model, n, ok, tc.want)
		}
	}
}

func TestOfflineExactCount_NeverPresentsANeighboursCountAsExact(t *testing.T) {
	for _, m := range []string{"claude-sonnet-5-5", "anthropic/claude-opus-5-5", "gemini-3-pro", "google/gemini-2.5-flash", "amazon/nova-pro", "x-ai/grok-4.7", "my-company-model", ""} {
		if n, ok := OfflineExactCount("hello", m); ok {
			t.Errorf("%q: %d presented as exact", m, n)
		}
		if n := NearestCount("hello world", m); n < 1 || n > 4 {
			t.Errorf("%q: nearest count %d for two words", m, n)
		}
	}
}

func TestPrefixAndSuffix_HoldTheLimitAndCutBetweenCharacters(t *testing.T) {
	text := strings.Repeat("Le café est payé, 日本語 👨‍👩‍👧 12345. ", 400)
	for _, model := range []string{"deepseek-chat", "claude-sonnet-5-5", "unknown"} {
		for _, limit := range []int{1, 7, 100, 2500} {
			p, s := Prefix(text, model, limit), Suffix(text, model, limit)
			if !strings.HasPrefix(text, p) || !strings.HasSuffix(text, s) || !utf8.ValidString(p) || !utf8.ValidString(s) {
				t.Fatalf("%s %d: not a clean beginning or end", model, limit)
			}
			if a, b := NearestCount(p, model), NearestCount(s, model); a > limit || b > limit || (limit >= 100 && (a < limit*9/10 || b < limit*9/10)) {
				t.Errorf("%s: limit %d gives a beginning of %d and an end of %d tokens", model, limit, a, b)
			}
		}
	}
	if Prefix("short", "gpt-4o", 100) != "short" || Prefix("short", "gpt-4o", 0) != "" {
		t.Error("a text that fits is whole, and no room gives nothing")
	}
}

func TestOfflineExactCount_IsTheSameFromManyGoroutines(t *testing.T) {
	want, _ := OfflineExactCount("the same text, counted everywhere", "glm-5")
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			for range 200 {
				if n, _ := OfflineExactCount("the same text, counted everywhere", "glm-5"); n != want {
					t.Errorf("%d, want %d", n, want)
					return
				}
			}
		})
	}
	wg.Wait()
}
