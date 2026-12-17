package contextcompact

import (
	"fmt"
	"strings"

	"github.com/tidert/tidert/runtime/internal/application/sessionstore"
)

const owedNotesHeader = "WHAT THE USER SAID SINCE THEN (the beginning of each message, in order; a full summary of this part is being written):"

// RecapWithNotes is the recap a conversation goes on with when messages leave the context and the model could not
// summarize them: the earlier recap as it is, then the beginning of everything the user said since. It needs no model, and
// it holds at most maxTokens on top of the earlier recap.
func RecapWithNotes(earlier string, owed []sessionstore.Message, maxTokens int, model string) string {
	var said []string
	for i := range owed {
		if owed[i].Role == "user" {
			if txt := strings.TrimSpace(messageText(owed[i])); txt != "" {
				said = append(said, txt)
			}
		}
	}
	base := strings.TrimSpace(WithoutNotes(earlier))
	if len(said) == 0 {
		return frameHandoff(base)
	}
	notes := ""
	for _, chars := range []int{400, 240, 120, 80} {
		notes = userNotes(said, chars)
		if fitsRecap(notes, maxTokens, model) {
			break
		}
	}
	for left := len(said); left > 1 && !fitsRecap(notes, maxTokens, model); {
		left = left * 3 / 4
		notes = fmt.Sprintf("- (%d older messages are in the conversation history)\n", len(said)-left) + userNotes(said[len(said)-left:], 80)
	}
	return frameHandoff(strings.TrimSpace(base + "\n\n" + owedNotesHeader + "\n" + notes))
}

func userNotes(said []string, chars int) string {
	var b strings.Builder
	for _, s := range said {
		b.WriteString("- ")
		b.WriteString(clip(s, chars))
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

// WithoutNotes is a recap without those notes: what the model wrote, for the next summary to start from.
func WithoutNotes(recap string) string {
	recap = unframeHandoff(recap)
	if i := strings.Index(recap, owedNotesHeader); i >= 0 {
		return strings.TrimSpace(recap[:i])
	}
	return recap
}
