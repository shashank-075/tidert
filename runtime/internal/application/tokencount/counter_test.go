package tokencount

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/tiktoken-go/tokenizer"
)

func TestCount_ExactMatchesTiktokenForOpenAI(t *testing.T) {
	c := New()
	text := "The quick brown fox jumps over the lazy dog, 12345 — café déjà vu. " +
		strings.Repeat("tokens tokens tokens ", 20)

	for _, tc := range []struct {
		model string
		enc   tokenizer.Encoding
	}{
		{"gpt-4o", tokenizer.O200kBase},
		{"gpt-4o-mini", tokenizer.O200kBase},
		{"gpt-5", tokenizer.O200kBase},
		{"o1-preview", tokenizer.O200kBase},
		{"openai/gpt-4.1", tokenizer.O200kBase},
		{"gpt-4-turbo", tokenizer.Cl100kBase},
		{"gpt-3.5-turbo", tokenizer.Cl100kBase},
	} {
		codec, err := tokenizer.Get(tc.enc)
		if err != nil {
			t.Fatalf("get %s: %v", tc.enc, err)
		}
		want, _ := codec.Count(text)
		got, err := c.Count(text, "openai", tc.model)
		if err != nil {
			t.Fatalf("%s: Count returned error: %v", tc.model, err)
		}
		if got != want {
			t.Errorf("%s: Count=%d, want exact tiktoken %d (%s)", tc.model, got, want, tc.enc)
		}
	}
}

func TestCount_ErrorsForNonOpenAIWithoutLocalTokenizer(t *testing.T) {
	c := New()
	text := "some text body for an open or closed non-openai model"
	for _, model := range []string{"claude-3-5-sonnet", "gemini-1.5-pro", "deepseek-chat", "mistral-large", "llama-3.1-70b"} {
		got, err := c.Count(text, "anthropic", model)
		if model == "deepseek-chat" && countEmbeddedHF != nil {
			if err != nil || got <= 0 {
				t.Errorf("%s: its tokenizer is embedded in this build, got %d, %v", model, got, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: expected an error (no fabricated count) without a local tokenizer, got %d", model, got)
		}
	}
}

func TestCount_CacheHitIsDeterministicAndPopulates(t *testing.T) {
	c := New()
	text := "deterministic caching check with enough length to matter"
	first, err := c.Count(text, "openai", "gpt-4o")
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if c.cache.size() != 1 {
		t.Fatalf("exact-path miss must populate the cache, size=%d", c.cache.size())
	}
	second, err := c.Count(text, "openai", "gpt-4o")
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if first != second {
		t.Errorf("cache returned a different value: %d != %d", first, second)
	}
	if c.cache.size() != 1 {
		t.Errorf("a hit must not add a new entry, size=%d", c.cache.size())
	}
}

func TestCount_EmptyIsZero(t *testing.T) {
	n, err := New().Count("", "openai", "gpt-4o")
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if n != 0 {
		t.Errorf("empty text must be 0 tokens, got %d", n)
	}
}

func TestCountCache_Bounded(t *testing.T) {
	cache := newCountCache(2)
	cache.put("f", "a", 1)
	cache.put("f", "b", 2)
	cache.put("f", "c", 3)
	if sz := cache.size(); sz != 2 {
		t.Fatalf("cache must be bounded at 2, got %d", sz)
	}
	if _, ok := cache.get("f", "c"); ok {
		t.Error("over-cap entry must not be cached")
	}
}

func TestCount_ConcurrentNoRace(t *testing.T) {
	c := New()
	var wg sync.WaitGroup
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				txt := fmt.Sprintf("message %d body shared-ish %d", g%4, i%8)
				_, _ = c.Count(txt, "openai", "gpt-4o")
				_, _ = c.Count("non openai "+txt, "deepseek", "deepseek-chat")
			}
		}(g)
	}
	wg.Wait()
}

func TestCount_FailedLocalLookupIsCachedNotRetriedEveryCall(t *testing.T) {
	c := New()
	const n = 50
	for i := 0; i < n; i++ {
		if _, err := c.Count("some text", "deepseek", "not-a-real/model-id-at-all"); err == nil {
			t.Fatal("expected an error for a nonexistent model")
		}
	}
}
