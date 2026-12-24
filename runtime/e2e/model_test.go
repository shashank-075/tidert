//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/tokencount"
)

// A rule makes the model call a tool when the user's last message contains
// When. Tool is matched against the end of the offered tool names, so
// "write" matches "filesystem__write" and "open_cart" "context_builder__app_open_cart".
type rule struct {
	When string
	Tool string
	Args func(last string) map[string]any
}

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type chatRequest struct {
	Messages []chatMessage `json:"messages"`
	Tools    []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
	Stream              bool `json:"stream"`
	MaxTokens           int  `json:"max_tokens"`
	MaxCompletionTokens int  `json:"max_completion_tokens"`
}

// model is an OpenAI-compatible model that answers from rules: it calls the
// tool of the first rule whose text the last user message contains, answers
// "Done: <result>" after a tool result, and echoes anything else.
type model struct {
	srv   *httptest.Server
	mu    sync.Mutex
	rules []rule
	auth  []string
	// window, when set, refuses a request whose messages hold more
	// characters, the way a provider refuses a context that is too long.
	window int
	// tokenizer, when set, measures requests and the window in that model's tokens, four of them framing each message,
	// and the model reports them as a provider does.
	tokenizer string
	// scale makes the provider count more than its tokenizer, as a provider whose vocabulary is not published does.
	scale float64
	// unseen is added for each tool call sent back: text the provider counts and the runtime does not.
	unseen int
	// summaryFault says how the nth summary call goes wrong: "error", "empty", "cut" at the length limit, "slow", "late" by 150 ms, or "".
	summaryFault func(n int) string
	refused      int
	sizes        []int
	summaries    int
	// delay holds each answer back, so a test can act while a turn runs.
	delay time.Duration
	calls int
	// inputs holds, for each request, the text of all its messages.
	inputs []string
	// heads holds, for each request, its first message and its last one.
	heads [][2]string
}

func newModel() *model {
	m := &model{}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serve))
	return m
}

func (m *model) url() string { return m.srv.URL + "/v1" }

func (m *model) setRules(rs ...rule) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rules = rs
}

func (m *model) setDelay(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.delay = d
}

func (m *model) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *model) summaryCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.summaries
}

func (m *model) setWindow(chars int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.window = chars
}

func (m *model) stats() (refused int, sizes []int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.refused, append([]int(nil), m.sizes...)
}

// saw reports whether a request sent to the model held text.
func (m *model) saw(text string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, in := range m.inputs {
		if strings.Contains(in, text) {
			return true
		}
	}
	return false
}

// sawTogether reports whether one request held every text.
func (m *model) sawTogether(texts ...string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.ContainsFunc(m.inputs, func(in string) bool {
		return !slices.ContainsFunc(texts, func(t string) bool { return !strings.Contains(in, t) })
	})
}

// inputWith returns the last request whose messages hold text.
func (m *model) inputWith(text string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.inputs) - 1; i >= 0; i-- {
		if strings.Contains(m.inputs[i], text) {
			return m.inputs[i]
		}
	}
	return ""
}

// without counts the conversation requests that end with a message holding last and do not start with text.
func (m *model) without(text, last string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.heads {
		if strings.HasPrefix(r[1], last) && !strings.Contains(r[0], text) {
			n++
		}
	}
	return n
}

// quoting counts the requests that hold a text of the given form.
func (m *model) quoting(re *regexp.Regexp) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, in := range m.inputs {
		if re.MatchString(in) {
			n++
		}
	}
	return n
}

func (m *model) seenAuth() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.auth...)
}

func textOf(c any) string {
	switch v := c.(type) {
	case string:
		return v
	case []any:
		var b strings.Builder
		for _, p := range v {
			if part, ok := p.(map[string]any); ok {
				if t, ok := part["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}

// imagesOf is the addresses of the pictures of a message.
func imagesOf(c any) string {
	parts, _ := c.([]any)
	var b strings.Builder
	for _, p := range parts {
		if part, ok := p.(map[string]any); ok {
			if image, ok := part["image_url"].(map[string]any); ok {
				_, _ = fmt.Fprintf(&b, " <%v>", image["url"])
			}
		}
	}
	return b.String()
}

func (m *model) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSONBody(w, map[string]any{"object": "list", "data": []map[string]any{{"id": "mock", "object": "model"}}})
		return
	}
	var req chatRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	size := 0
	var input strings.Builder
	m.mu.Lock()
	tokenizer, scale, unseen := m.tokenizer, m.scale, m.unseen
	m.mu.Unlock()
	if scale == 0 {
		scale = 1
	}
	for _, msg := range req.Messages {
		text := textOf(msg.Content)
		if msg.Role == "tool" {
			size += unseen
		}
		if tokenizer != "" {
			n, _ := tokencount.OfflineExactCount(text, tokenizer)
			size += int(float64(n)*scale) + 4
		} else {
			size += len(text)
		}
		input.WriteString(text)
		input.WriteString(imagesOf(msg.Content))
		input.WriteString("\n")
	}
	for _, t := range req.Tools {
		if tokenizer != "" {
			n, _ := tokencount.OfflineExactCount(t.Function.Name, tokenizer)
			size += n + 8
		}
	}
	m.mu.Lock()
	m.auth = append(m.auth, r.Header.Get("Authorization"))
	m.calls++
	if len(req.Messages) > 0 && strings.Contains(textOf(req.Messages[0].Content), "You are compacting") {
		m.summaries++
	}
	rules := m.rules
	window := m.window
	delay := m.delay
	m.sizes = append(m.sizes, size)
	m.inputs = append(m.inputs, input.String())
	if n := len(req.Messages); n > 0 {
		m.heads = append(m.heads, [2]string{textOf(req.Messages[0].Content), textOf(req.Messages[n-1].Content)})
	}
	if window > 0 && size > window {
		m.refused++
	}
	m.mu.Unlock()
	if delay > 0 && req.Stream {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if window > 0 && size > window {
		stated, asked := window/4, size/4
		if tokenizer != "" {
			stated, asked = window, size
		}
		w.WriteHeader(http.StatusBadRequest)
		writeJSONBody(w, map[string]any{"error": map[string]any{"message": fmt.Sprintf("This model's maximum context length is %d tokens. However, your messages resulted in %d tokens.", stated, asked), "type": "invalid_request_error", "code": "context_length_exceeded"}})
		return
	}

	last := chatMessage{}
	if n := len(req.Messages); n > 0 {
		last = req.Messages[n-1]
	}
	text := textOf(last.Content)
	if _, words, ok := strings.Cut(text, "</turn_context>"); ok {
		text = strings.TrimLeft(words, "\n") // a model answers what the user wrote, not the context in front of it
	}
	reply, tool, args := "Echo: "+text, "", map[string]any{}
	if last.Role == "tool" {
		reply = "Done: " + text
	} else {
		for _, ru := range rules {
			if !strings.Contains(text, ru.When) {
				continue
			}
			for _, t := range req.Tools {
				name := t.Function.Name
				cut := len(name) - len(ru.Tool) - 1
				if name == ru.Tool || (cut >= 0 && strings.HasSuffix(name, ru.Tool) && strings.ContainsRune("_.", rune(name[cut]))) {
					tool = name
					break
				}
			}
			if tool != "" {
				if ru.Args != nil {
					args = ru.Args(text)
				}
				break
			}
		}
	}
	finish := "stop"
	if tokenizer != "" && len(req.Messages) > 0 && strings.Contains(textOf(req.Messages[0].Content), "You are compacting") {
		reply = summaryOf(text)
		m.mu.Lock()
		fault := ""
		if m.summaryFault != nil {
			fault = m.summaryFault(m.summaries)
		}
		m.mu.Unlock()
		switch fault {
		case "error":
			w.WriteHeader(http.StatusInternalServerError)
			writeJSONBody(w, map[string]any{"error": map[string]any{"message": "the model is overloaded", "type": "server_error"}})
			return
		case "empty":
			reply = ""
		case "cut":
			reply, finish = reply[:len(reply)/3], "length"
		case "late":
			time.Sleep(150 * time.Millisecond)
		case "slow":
			time.Sleep(3 * time.Second)
		}
	}
	if limit := max(req.MaxTokens, req.MaxCompletionTokens); limit > 0 && len(reply) > limit*4 {
		reply = reply[:limit*4]
	}
	usage := map[string]int{"prompt_tokens": 20, "completion_tokens": 5, "total_tokens": 25}
	if tokenizer != "" {
		out, _ := tokencount.OfflineExactCount(reply, tokenizer)
		usage = map[string]int{"prompt_tokens": size, "completion_tokens": out, "total_tokens": size + out}
	}
	writeCompletion(w, req.Stream, reply, tool, args, usage, finish)
}

func writeCompletion(w http.ResponseWriter, stream bool, reply, tool string, args map[string]any, usage map[string]int, finish string) {
	id := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	argText, _ := json.Marshal(args)
	call := map[string]any{"id": id + "-call", "type": "function", "function": map[string]any{"name": tool, "arguments": string(argText)}}
	if !stream {
		msg := map[string]any{"role": "assistant", "content": reply}
		if tool != "" {
			msg = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{call}}
			finish = "tool_calls"
		}
		writeJSONBody(w, map[string]any{"id": id, "object": "chat.completion", "choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}}, "usage": usage})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(delta map[string]any, finish any, withUsage bool) {
		chunk := map[string]any{"id": id, "object": "chat.completion.chunk", "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
		if withUsage {
			chunk["usage"] = usage
		}
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	if tool != "" {
		call["index"] = 0
		send(map[string]any{"role": "assistant", "tool_calls": []any{call}}, nil, false)
		send(map[string]any{}, "tool_calls", true)
	} else {
		send(map[string]any{"role": "assistant", "content": reply}, nil, false)
		send(map[string]any{}, finish, true)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func writeJSONBody(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

var messageIDRe = regexp.MustCompile(`message_id ([0-9a-f-]{36})`)

var rememberRe = regexp.MustCompile(`the backstage word of night \d+ is [a-z]+-[a-z]+`)

// summaryOf is what a careful model writes when it compacts: a few hundred words whatever the size of what it read, and
// at their end everything it was asked to remember.
func summaryOf(transcript string) string {
	words := strings.Fields(transcript)
	var b strings.Builder
	b.WriteString("MISSION: keep the conversation going.\nPROGRESS:\n")
	for i := 0; i < len(words) && b.Len() < 3200; i += max(len(words)/400, 1) {
		b.WriteString(words[i])
		b.WriteByte(' ')
	}
	b.WriteString("\nKEY FACTS:\n")
	seen := map[string]bool{}
	for _, f := range rememberRe.FindAllString(transcript, -1) {
		if !seen[f] {
			seen[f] = true
			b.WriteString("- " + f + "\n")
		}
	}
	return b.String()
}
