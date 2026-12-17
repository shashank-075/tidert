package contextcompact

import (
	"regexp"
	"strconv"
	"strings"
)

var overflowMarkers = []string{
	"maximum context length",
	"context_length_exceeded",
	"context window",
	"context length",
	"reduce the length of the messages",
	"too many tokens",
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

// A quota on tokens per minute speaks of too many tokens too, and a shorter request does not lift it.
var quotaMarkers = []string{
	"rate limit",
	"rate_limit",
	"throttl",
	"per minute",
	"please wait",
	"too many requests",
}

func IsContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	for _, m := range quotaMarkers {
		if strings.Contains(s, m) {
			return false
		}
	}
	for _, m := range overflowMarkers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

var overflowWindowRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)maximum context length is (\d+) tokens`),
	regexp.MustCompile(`(?i)prompt is too long: \d+ tokens > (\d+) maximum`),
	regexp.MustCompile(`(?i)context (?:window|length) (?:of|is) (\d+) tokens`),
	regexp.MustCompile(`(?i)maximum prompt length is (\d+)`),
	regexp.MustCompile(`(?i)exceeds the maximum number of tokens allowed \((\d+)\)`),
	regexp.MustCompile(`(?i)exceed context limit: \d+ \+ \d+ > (\d+)`),
}

// WindowFromOverflow reads the model's context window from a provider's
// "context too long" error, or 0 when the error does not state it.
func WindowFromOverflow(err error) int {
	if err == nil {
		return 0
	}
	for _, re := range overflowWindowRes {
		if m := re.FindStringSubmatch(err.Error()); m != nil {
			if n, cerr := strconv.Atoi(m[1]); cerr == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

var overflowRequestRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\((\d+) in the messages`),
	regexp.MustCompile(`(?i)your messages resulted in (\d+) tokens`),
	regexp.MustCompile(`(?i)prompt is too long: (\d+) tokens`),
	regexp.MustCompile(`(?i)input token count \(?(\d+)\)? exceeds`),
	regexp.MustCompile(`(?i)exceed context limit: (\d+) \+`),
}

// RequestedFromOverflow reads, from a provider's "context too long" error, how many tokens the provider counted in the
// refused request, or 0 when the error does not say.
func RequestedFromOverflow(err error) int {
	if err == nil {
		return 0
	}
	for _, re := range overflowRequestRes {
		if m := re.FindStringSubmatch(err.Error()); m != nil {
			if n, cerr := strconv.Atoi(m[1]); cerr == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func EmergencyKeepRecent(keepRecent int) int {
	if keepRecent <= 0 {
		keepRecent = defaultKeepRecent
	}
	half := keepRecent / 2
	if half < 4 {
		return 4
	}
	return half
}
