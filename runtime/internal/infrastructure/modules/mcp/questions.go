package mcp

import (
	"context"
	"errors"
	"slices"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
	"github.com/tidert/tidert/runtime/pkg/module"
)

var errAsksElsewhere = errors.New("the server asks the user a question here, which only its tools can do")

// questionsOnlyWithoutSession hides from the servers with a handshake that the user can be asked: they ask in the
// middle of a call, and would hold it open for as long as the person takes. They keep the way they had without it.
func questionsOnlyWithoutSession(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		if opening, ok := req.GetParams().(*mcpsdk.InitializeParams); ok && opening.Capabilities != nil {
			opening.Capabilities.Elicitation = nil
		}
		return next(ctx, method, req)
	}
}

// answersOf puts the user's answers on the call that asked for them.
func answersOf(ctx context.Context, params *mcpsdk.CallToolParams) {
	in := module.ToolInputFrom(ctx)
	if in == nil {
		return
	}
	params.RequestState = in.State
	if len(in.Answers) == 0 {
		return
	}
	params.InputResponses = make(mcpsdk.InputResponseMap, len(in.Answers))
	for id, a := range in.Answers {
		params.InputResponses[id] = &mcpsdk.ElicitResult{Action: a.Action, Content: a.Content}
	}
}

func questionsOf(res *mcpsdk.CallToolResult) tool.Result {
	if len(res.InputRequests) == 0 && res.RequestState == "" {
		return tool.Result{Error: "The server is busy: call this tool again later."}
	}
	asked := module.ToolQuestions{State: res.RequestState}
	for id, r := range res.InputRequests {
		e, ok := r.(*mcpsdk.ElicitParams)
		if !ok {
			return tool.Result{Error: "The server asks for something that only the server can get. Nothing was done."}
		}
		schema, _ := e.RequestedSchema.(map[string]any)
		asked.Questions = append(asked.Questions, module.ToolQuestion{ID: id, Message: e.Message, URL: e.URL, Schema: schema})
	}
	slices.SortFunc(asked.Questions, func(a, b module.ToolQuestion) int { return strings.Compare(a.ID, b.ID) })
	return tool.Result{
		Error:    "This tool needs an answer from the user, who cannot be asked here. Nothing was done.",
		Metadata: map[string]any{module.InputRequired: asked},
	}
}
