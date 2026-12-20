package contextcompact

import (
	"errors"
	"testing"
)

func TestIsContextOverflow(t *testing.T) {
	overflow := []string{
		"This model's maximum context length is 8192 tokens",
		"error code: context_length_exceeded",
		"the context window has been exceeded",
		"Please reduce the length of the messages",
		"too many tokens in the request",
		"you hit the token limit",
		"prompt is too long: 250000 tokens",
		"The input token count (1200000) exceeds the maximum number of tokens allowed (1048576).",
		"input length and `max_tokens` exceed context limit: 190000 + 20000 > 200000",
		"Input is too long for requested model.",
		"Prompt contains 40000 tokens, too large for model with 32768 maximum context length",
		"Prompt exceeds max length",
		"Range of input length should be [1, 129024]",
		"This model's maximum prompt length is 131072 but the request contains 140000 tokens.",
	}
	for _, s := range overflow {
		if !IsContextOverflow(errors.New(s)) {
			t.Errorf("IsContextOverflow(%q) = false, want true", s)
		}
	}

	notOverflow := []string{"rate limited", "invalid api key", "connection refused", "",
		"ThrottlingException: Too many tokens, please wait before trying again.",
		"Rate limit reached for tokens per minute: you hit the token limit"}
	for _, s := range notOverflow {
		if IsContextOverflow(errors.New(s)) {
			t.Errorf("IsContextOverflow(%q) = true, want false", s)
		}
	}
	if IsContextOverflow(nil) {
		t.Error("IsContextOverflow(nil) = true, want false")
	}
}

func TestEmergencyKeepRecent(t *testing.T) {
	cases := []struct{ in, want int }{
		{20, 10}, {10, 5}, {8, 4}, {6, 4}, {4, 4}, {0, 4},
	}
	for _, c := range cases {
		if got := EmergencyKeepRecent(c.in); got != c.want {
			t.Errorf("EmergencyKeepRecent(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestWindowFromOverflow(t *testing.T) {
	for msg, want := range map[string]int{
		"This model's maximum context length is 128000 tokens. However, your messages resulted in 130512 tokens.": 128000,
		"prompt is too long: 210331 tokens > 200000 maximum":                                                      200000,
		"This model's maximum prompt length is 131072 but the request contains 140000 tokens.":                    131072,
		"The input token count (1200000) exceeds the maximum number of tokens allowed (1048576).":                 1048576,
		"input length and `max_tokens` exceed context limit: 190000 + 20000 > 200000":                             200000,
		"the context window of 32768 tokens was exceeded":                                                         32768,
		"context_length_exceeded": 0,
		"rate limited":            0,
	} {
		if got := WindowFromOverflow(errors.New(msg)); got != want {
			t.Errorf("%q: got %d, want %d", msg, got, want)
		}
	}
	if WindowFromOverflow(nil) != 0 {
		t.Error("no error, no window")
	}
}

func TestRequestedFromOverflow(t *testing.T) {
	for msg, want := range map[string]int{
		"This model's maximum context length is 128000 tokens. However, your messages resulted in 130512 tokens.":                                      130512,
		"This model's maximum context length is 128000 tokens. However, you requested 132608 tokens (128512 in the messages, 4096 in the completion).": 128512,
		"prompt is too long: 210331 tokens > 200000 maximum":                                                                                           210331,
		"The input token count (1100000) exceeds the maximum number of tokens allowed (1048576).":                                                      1100000,
		"exceed context limit: 30000 + 4096 > 32768":                                                                                                   30000,
		"context_length_exceeded": 0,
	} {
		if got := RequestedFromOverflow(errors.New(msg)); got != want {
			t.Errorf("%q: got %d, want %d", msg, got, want)
		}
	}
}
