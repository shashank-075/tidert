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
}

func IsContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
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
