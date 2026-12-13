package main

import (
	"encoding/json"
	"errors"
	"strings"
)

const caseFormat = "tide.case.v1"

type datasetCase struct {
	Format string `json:"format"`
	Source struct {
		SessionID string `json:"session_id"`
		AppID     string `json:"app_id"`
	} `json:"source"`
	Turns []struct {
		User  string `json:"user"`
		Steps []struct {
			Tool   string `json:"tool"`
			CallID string `json:"call_id"`
			Args   string `json:"args"`
			Result string `json:"result"`
			Error  bool   `json:"error"`
			Missed bool   `json:"missed"`
		} `json:"steps"`
		CostUSD float64 `json:"cost_usd"`
	} `json:"turns"`
}

// caseSource reads a dataset case: the user messages to send again and the
// tool results to answer from, as the gateway saw them.
func caseSource(raw []byte) (*source, error) {
	var c datasetCase
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, errors.New("the case is not valid " + caseFormat + ": " + err.Error())
	}
	src := &source{tools: map[string]int{}}
	src.session, _, _ = strings.Cut(c.Source.SessionID, "::")
	src.agent = c.Source.AppID
	for _, t := range c.Turns {
		if strings.TrimSpace(t.User) == "" {
			continue
		}
		src.messages = append(src.messages, t.User)
		src.costUSD += t.CostUSD
		src.costUpTo = append(src.costUpTo, src.costUSD)
		for _, s := range t.Steps {
			if s.Missed || s.Tool == "" {
				continue
			}
			args := map[string]any{}
			if strings.TrimSpace(s.Args) != "" {
				_ = json.Unmarshal([]byte(s.Args), &args)
			}
			status := "completed"
			if s.Error {
				status = "errored"
			}
			tool := map[string]any{"call_id": s.CallID, "name": s.Tool, "arguments": args, "status": status, "parts": []map[string]string{{"type": "text", "text": s.Result}}}
			if s.Error {
				tool["error"] = s.Result
			}
			line, _ := json.Marshal(map[string]any{"type": "tool_result", "session_id": src.session, "tool": tool})
			src.results.Write(line)
			src.results.WriteByte('\n')
			src.toolCalls++
			src.tools[s.Tool]++
		}
	}
	if src.session == "" {
		return nil, errors.New("the case names no conversation")
	}
	if len(src.messages) == 0 {
		return nil, errors.New("the case has no user message to replay")
	}
	return src, nil
}
