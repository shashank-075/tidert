package channelhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tidert/tidert/runtime/internal/platform/brand"
	"github.com/tidert/tidert/runtime/pkg/channel"
)

// ErrNoConversation means the conversation of a person was deleted: they start a new one.
var ErrNoConversation = errors.New("the conversation no longer exists")

// ErrAskClosed says that nothing waits for this decision any more.
var ErrAskClosed = errors.New("nothing waits for this decision")

var errTokenExpired = channel.Temporary(0, "the token of the user is no longer accepted")

// API runs turns through the runtime's public API, with the rights of a project key acting for one named user.
type API struct {
	base string
	key  func(instance string) string
	http *http.Client
	// projects holds the id of the project of each key.
	projects sync.Map
	// Renew returns a new token for a person whose own has expired.
	Renew func(ctx context.Context, instance string, person Person) (string, error)
	// ResumeText precedes a message whose turn was cut by a restart of the runtime, when the agent gets it again.
	ResumeText string
}

const (
	apiWait = 90 * time.Second
	// maxResumes is how many restarts one message goes through before the person is told it failed.
	maxResumes = 3
)

// NewAPI takes the address of the runtime and the project key of each instance.
func NewAPI(base string, key func(instance string) string) *API {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Every waiting turn holds a connection to the same host: keep them instead of opening one per call.
	transport.MaxIdleConns, transport.MaxIdleConnsPerHost = 0, 1024
	return &API{base: strings.TrimRight(base, "/"), key: key, http: &http.Client{Transport: transport, Timeout: apiWait + 30*time.Second},
		ResumeText: "[The runtime restarted while you were answering this message. Go on from what the conversation shows is already done, and do not do it again.]"}
}

func (a *API) Open(ctx context.Context, instance, app string, person Person) (string, error) {
	var made struct {
		ID string `json:"id"`
	}
	if err := a.post(ctx, instance, person, "/v1/conversations", map[string]any{"agent": app}, &made); err != nil {
		return "", err
	}
	if made.ID == "" {
		return "", channel.Temporary(0, "the runtime returned no conversation")
	}
	return made.ID, nil
}

// Run posts the message and waits for the end of the turn. Each wait posts the same message id, which the runtime
// runs once: a turn of an hour, a lost connection or another host taking over never runs it twice. A turn cut by a
// restart of the runtime is over, so the agent gets the message again, under an id every host derives the same way.
func (a *API) Run(ctx context.Context, turn Turn) (Answer, error) {
	return a.follow(ctx, turn, nil, "")
}

// Decide sends a decision. Sending it again returns what the turn did since.
func (a *API) Decide(ctx context.Context, turn Turn, ask string, d Decision) (Answer, error) {
	body := map[string]any{"decision": "deny", "wait": int(apiWait.Seconds())}
	if d.Approve {
		body["decision"] = "approve"
	}
	if d.Answer != "" {
		body["answer"] = d.Answer
	}
	return a.follow(ctx, turn, body, "/v1/conversations/"+url.PathEscape(turn.Person.Conversation)+"/approvals/"+url.PathEscape(ask))
}

func (a *API) Waits(ctx context.Context, instance string, person Person) (bool, error) {
	if person.Conversation == "" {
		return false, nil
	}
	var now struct {
		Pending []apiAsk `json:"pending_approvals"`
	}
	err := a.call(ctx, http.MethodGet, instance, person, "/v1/conversations/"+url.PathEscape(person.Conversation), "", nil, &now)
	if errors.Is(err, ErrNoConversation) {
		return false, nil
	}
	return slices.ContainsFunc(now.Pending, func(p apiAsk) bool { return !p.TurnEnded }), err
}

func (a *API) Cancel(ctx context.Context, instance string, person Person) error {
	var out struct{}
	return a.post(ctx, instance, person, "/v1/conversations/"+url.PathEscape(person.Conversation)+"/cancel", map[string]any{}, &out)
}

// follow sends a message, or the decision of an ask, and waits until its turn ends or asks something.
func (a *API) follow(ctx context.Context, turn Turn, body map[string]any, path string) (Answer, error) {
	message := func(id, text string) {
		body = map[string]any{"content": text, "client_message_id": id, "wait": int(apiWait.Seconds())}
		if turn.Asked {
			body["keep_approvals"] = true
		} else {
			// A message sent instead of a decision closes the ask: its action is not run.
			body["supersede_approvals"] = true
		}
		if len(turn.Person.Context) > 0 {
			body["context"] = turn.Person.Context
		}
		if len(turn.Files) > 0 {
			body["attachments"] = turn.Files
		}
		path = "/v1/conversations/" + url.PathEscape(turn.Person.Conversation) + "/messages"
	}
	if body == nil {
		message(turn.MessageID, turn.Text)
	}
	resumes, renewed := 0, false
	// By the turns a restart cut.
	var given []Attachment
	var called []ToolCall
	for {
		var out struct {
			Status  string `json:"status"`
			Replies []struct {
				Content string `json:"content"`
			} `json:"replies"`
			EndedByTool bool         `json:"ended_by_tool"`
			Files       []Attachment `json:"files"`
			Tools       []ToolCall   `json:"tool_calls"`
			Pending     []apiAsk     `json:"pending_approvals"`
			Error       struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		err := a.post(ctx, turn.Instance, turn.Person, path, body, &out)
		if errors.Is(err, errTokenExpired) && !renewed && a.Renew != nil {
			// A turn may last longer than the token it started with.
			if turn.Person.Token, err = a.Renew(ctx, turn.Instance, turn.Person); err != nil {
				return Answer{}, err
			}
			renewed = true
			continue
		}
		renewed = false
		if err != nil {
			return Answer{}, err
		}
		var said []string
		for _, r := range out.Replies {
			if text := strings.TrimSpace(r.Content); text != "" {
				said = append(said, text)
			}
		}
		if turn.LastOnly && out.EndedByTool {
			// The agent gave no answer: it only spoke between its tool calls.
			said = nil
		}
		if turn.LastOnly && len(said) > 1 {
			said = said[len(said)-1:]
		}
		answer := Answer{Text: strings.Join(said, "\n\n"), Files: append(given, out.Files...), Tools: append(called, out.Tools...), User: turn.Person.UserID, Conversation: turn.Person.Conversation, App: turn.Person.App, Sender: turn.Person.Sender}
		switch out.Status {
		case "completed", "waiting_approval":
			for _, p := range out.Pending {
				if ask, ok := turn.Texts.withDefaults().ask(p); ok {
					answer.Asks = append(answer.Asks, ask)
				}
			}
			// What a turn waits for comes before what an earlier one left open.
			slices.SortStableFunc(answer.Asks, func(x, y Ask) int {
				switch {
				case x.Ended == y.Ended:
					return 0
				case y.Ended:
					return -1
				}
				return 1
			})
			return answer, nil
		case "running", "idle":
			// Not settled yet: wait again.
		default:
			if out.Error.Code == "daemon_restarted" && resumes < maxResumes {
				resumes++
				given = append(given, out.Files...)
				called = append(called, out.Tools...)
				message(turn.MessageID+".resume"+strconv.Itoa(resumes), a.ResumeText+"\n\n"+turn.Text)
				continue
			}
			return Answer{}, errors.New("the turn ended " + out.Status + ": " + out.Error.Message)
		}
		select {
		case <-ctx.Done():
			return Answer{}, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (a *API) post(ctx context.Context, instance string, person Person, path string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return a.send(ctx, instance, person, path, "application/json", bytes.NewReader(raw), out)
}

// Upload stores a file under the person's name.
func (a *API) Upload(ctx context.Context, instance string, person Person, path, name, mime string) (Attachment, error) {
	var out Attachment
	return out, a.sendFile(ctx, instance, person, "/v1/files?"+url.Values{"name": {name}}.Encode(), path, mime, &out)
}

// Transcribe returns what is said in an audio file.
func (a *API) Transcribe(ctx context.Context, instance, app string, person Person, path, name, mime string) (string, error) {
	var out struct {
		Text string `json:"text"`
	}
	err := a.sendFile(ctx, instance, person, "/v1/audio/transcriptions?"+url.Values{"agent": {app}, "name": {name}}.Encode(), path, mime, &out)
	if err == nil && strings.TrimSpace(out.Text) == "" {
		err = errors.New("nothing was heard in the audio")
	}
	return strings.TrimSpace(out.Text), err
}

func (a *API) sendFile(ctx context.Context, instance string, person Person, to, path, mime string, out any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if mime == "" {
		mime = "application/octet-stream"
	}
	return a.send(ctx, instance, person, to, mime, f, out)
}

func (a *API) send(ctx context.Context, instance string, person Person, path, contentType string, body io.Reader, out any) error {
	return a.call(ctx, http.MethodPost, instance, person, path, contentType, body, out)
}

func (a *API) call(ctx context.Context, method, instance string, person Person, path, contentType string, body io.Reader, out any) error {
	resp, err := a.do(ctx, method, instance, person, path, contentType, body)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return channel.Temporary(0, "the runtime's answer was cut: %v", err)
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return channel.Temporary(0, "the runtime's answer cannot be read: %v", err)
	}
	return nil
}

// Download writes a file of the person's conversation to path.
func (a *API) Download(ctx context.Context, instance string, person Person, f Attachment, path string) error {
	where := url.Values{"conversation": {person.Conversation}}
	if f.Grant != "" {
		where = url.Values{"grant": {f.Grant}}
	}
	from := "/v1/files/" + url.PathEscape(f.Hash) + "?" + where.Encode()
	resp, err := a.do(ctx, http.MethodGet, instance, person, from, "", nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	to, err := os.Create(path)
	if err != nil {
		return channel.Temporary(0, "no room for the file: %v", err)
	}
	if _, err = io.Copy(to, resp.Body); err != nil {
		_ = to.Close()
		return channel.Temporary(0, "the file was cut: %v", err)
	}
	return to.Close()
}

// do returns the runtime's answer when it accepted the request. The caller closes its body.
func (a *API) do(ctx context.Context, method, instance string, person Person, path, contentType string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.base+path, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if person.Token != "" {
		req.Header.Set("Authorization", "Bearer "+person.Token)
	} else {
		req.Header.Set("Authorization", "Bearer "+a.key(instance))
		req.Header.Set(brand.UserHeader, person.UserID)
		if person.BilledTo != "" {
			req.Header.Set(brand.BilledUserHeader, person.BilledTo)
		}
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, channel.Temporary(0, "the runtime does not answer: %v", err)
	}
	if resp.StatusCode < 300 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized && person.Token != "" {
		return nil, errTokenExpired
	}
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, channel.Temporary(0, "the runtime's answer was cut: %v", err)
	}
	var refused struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	_ = json.Unmarshal(answer, &refused)
	if refused.Error.Code == "conversation_not_found" {
		return nil, ErrNoConversation
	}
	if refused.Error.Code == "answer_pending" {
		return nil, ErrAskOpen
	}
	if refused.Error.Code == "approval_not_found" {
		return nil, ErrAskClosed
	}
	why := "the runtime refused: " + strconv.Itoa(resp.StatusCode) + " " + refused.Error.Code + " " + refused.Error.Message
	if refused.Error.Code == "transcription_unavailable" {
		return nil, errors.New(why) // this runtime has no speech service: trying again changes nothing
	}
	if refused.Error.Retryable || resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
		after, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return nil, channel.Temporary(time.Duration(after)*time.Second, "%s", why)
	}
	return nil, errors.New(why)
}
