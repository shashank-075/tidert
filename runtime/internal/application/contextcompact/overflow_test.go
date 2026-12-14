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
	}
	for _, s := range overflow {
		if !IsContextOverflow(errors.New(s)) {
			t.Errorf("IsContextOverflow(%q) = false, want true", s)
		}
	}

	notOverflow := []string{"rate limited", "invalid api key", "connection refused", ""}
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
		"the context window of 32768 tokens was exceeded":                                                         32768,
		"context_length_exceeded":                                                                                 0,
		"rate limited":                                                                                            0,
	} {
		if got := WindowFromOverflow(errors.New(msg)); got != want {
			t.Errorf("%q: got %d, want %d", msg, got, want)
		}
	}
	if WindowFromOverflow(nil) != 0 {
		t.Error("no error, no window")
	}
}
