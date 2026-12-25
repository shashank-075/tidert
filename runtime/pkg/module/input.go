package module

import "context"

// InputRequired is the metadata key under which a tool says that it needs answers from the user before it can go on.
// Its value is a ToolQuestions. The runtime asks them, then calls the tool again with a ToolInput.
const InputRequired = "input_required"

// ToolQuestions is what a tool asks before it goes on.
type ToolQuestions struct {
	// State is given back unchanged with the answers.
	State     string         `json:"state,omitempty"`
	Questions []ToolQuestion `json:"questions,omitempty"`
}

// ToolQuestion is one question: a form when Schema has properties, a page to open when URL is set, else a yes or a no.
type ToolQuestion struct {
	ID      string         `json:"id"`
	Message string         `json:"message"`
	URL     string         `json:"url,omitempty"`
	Schema  map[string]any `json:"schema,omitempty"`
}

const (
	AnswerAccept  = "accept"
	AnswerDecline = "decline"
)

// ToolAnswer is what the user did with a question.
type ToolAnswer struct {
	Action  string         `json:"action"`
	Content map[string]any `json:"content,omitempty"`
}

// ToolInput carries the answers of the user into the next call of the tool that asked.
type ToolInput struct {
	State   string                `json:"state,omitempty"`
	Answers map[string]ToolAnswer `json:"answers,omitempty"`
}

type toolInputKey struct{}

func WithToolInput(ctx context.Context, in *ToolInput) context.Context {
	return context.WithValue(ctx, toolInputKey{}, in)
}

// ToolInputFrom is nil on the first call of a tool.
func ToolInputFrom(ctx context.Context) *ToolInput {
	in, _ := ctx.Value(toolInputKey{}).(*ToolInput)
	return in
}
