//go:build localtok

package tokencount

import (
	"strings"
	"testing"
)

func TestEmbeddedFamiliesCountExactly(t *testing.T) {
	text := strings.Repeat(`{"deal_id":"af4a1d7c","fee":2500,"venue":"Metro Dance Club","date":"2027-02-20","contact":"booking@example.com"} `, 200)
	for _, tc := range []struct {
		model string
		want  int
	}{
		{"deepseek-v4.1-flash", 8001},
		{"deepseek/deepseek-v4.1-flash", 8001},
		{"qwen-4-max", 8801},
		{"glm-5", 7601},
		{"mimo-v2", 8801},
	} {
		n, ok := OfflineExactCount(text, tc.model)
		if !ok {
			t.Errorf("%s: no exact count, so the request would be measured at one token a byte (%d)", tc.model, len(text))
			continue
		}
		if n != tc.want {
			t.Errorf("%s: %d tokens, want %d: the embedded tokenizer changed", tc.model, n, tc.want)
		}
		if again, _ := OfflineExactCount(text, tc.model); again != n {
			t.Errorf("%s: two counts of the same text differ: %d then %d", tc.model, n, again)
		}
	}
}

func TestEmbeddedFamiliesDoNotClaimOtherModels(t *testing.T) {
	if _, ok := OfflineExactCount("hello", "claude-sonnet-5-5"); ok {
		t.Fatal("no embedded tokenizer covers this model; claiming an exact count would be a guess")
	}
}
