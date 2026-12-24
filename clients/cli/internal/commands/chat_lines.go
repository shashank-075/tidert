package commands

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/tidert/tidert/clients/cli/internal/client"
)

type chatAPI interface {
	CreateSession(ctx context.Context, appID string, req client.CreateSessionRequest) (*client.CreateSessionResponse, error)
	PostMessage(ctx context.Context, appID, sessionID, content, mode string) (*client.PostMessageResponse, error)
	Events(ctx context.Context, appID, sessionID string, since uint64) ([]client.SessionEvent, error)
}

var errChatTurnFailed = errors.New("the agent could not answer")

func runChatLines(ctx context.Context, c chatAPI, appID, sessionID, workdir string, in io.Reader, out, errOut io.Writer, poll time.Duration) error {
	if sessionID == "" {
		s, err := c.CreateSession(ctx, appID, client.CreateSessionRequest{Workdir: workdir})
		if err != nil {
			return err
		}
		sessionID = s.SessionID
	}
	fmt.Fprintf(errOut, "session %s\n", sessionID)
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		sent, err := c.PostMessage(ctx, appID, sessionID, line, "")
		if err != nil {
			return err
		}
		if err := awaitTurn(ctx, c, appID, sessionID, sent.Seq, out, errOut, poll); err != nil {
			return err
		}
	}
	return sc.Err()
}

func awaitTurn(ctx context.Context, c chatAPI, appID, sessionID string, since uint64, out, errOut io.Writer, poll time.Duration) error {
	started := false
	for {
		evs, err := c.Events(ctx, appID, sessionID, since)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			if ev.Seq > since {
				since = ev.Seq
			}
			switch ev.Type {
			case "turn_started":
				started = true
			case "assistant_message":
				if text := eventText(ev.Payload); text != "" {
					fmt.Fprintln(out, text)
				}
			case "approval_request":
				return fmt.Errorf("the agent waits for an approval, which needs the interactive chat: tide chat %s --session %s", appID, sessionID)
			case "error":
				if msg, _ := ev.Payload["message"].(string); msg != "" {
					fmt.Fprintln(errOut, msg)
				}
			case "turn_ended":
				if !started {
					continue
				}
				if st, _ := ev.Payload["status"].(string); st == "errored" || st == "interrupted" {
					return errChatTurnFailed
				}
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

func eventText(p map[string]any) string {
	if s, _ := p["content"].(string); s != "" {
		return s
	}
	parts, _ := p["parts"].([]any)
	var b strings.Builder
	for _, x := range parts {
		m, _ := x.(map[string]any)
		if m["type"] == "text" {
			if t, _ := m["text"].(string); t != "" {
				b.WriteString(t)
			}
		}
	}
	return b.String()
}
