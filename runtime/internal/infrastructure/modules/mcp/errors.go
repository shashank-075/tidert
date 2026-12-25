package mcp

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type MCPTransportError struct {
	Message   string
	Code      int
	Retryable bool
	Cause     error
	unsent    bool
}

func (e *MCPTransportError) Error() string { return e.Message }

func (e *MCPTransportError) Unwrap() error { return e.Cause }

func neverTaken(err error) bool {
	var te *MCPTransportError
	if errors.As(err, &te) && te.unsent {
		return true
	}
	var op *net.OpError
	return errors.Is(err, mcpsdk.ErrSessionMissing) || (errors.As(err, &op) && op.Op == "dial")
}

func notStarted(err error) bool {
	var exe *exec.Error
	return errors.As(err, &exe) || errors.Is(err, exec.ErrNotFound)
}

// localCodes are the codes the library gives to a call that got no answer.
var localCodes = map[int64]bool{-32004: true, -32005: true}

func answeredByServer(err error) bool {
	var answer *jsonrpc.Error
	return errors.As(err, &answer) && !localCodes[answer.Code] && !errors.Is(err, mcpsdk.ErrSessionMissing)
}

func unknownOutcome(err error) error {
	return &MCPTransportError{
		Message: "the connection was lost before the server answered: the action may have been done. Check before doing it again. (" + err.Error() + ")",
		Code:    -1, Cause: err,
	}
}

func transportErr(format string, args ...any) *MCPTransportError {
	return &MCPTransportError{Message: fmt.Sprintf(format, args...), Code: -1, Retryable: true}
}

var (
	httpStatusRe = regexp.MustCompile(`\b([45]\d\d)\b`)
	// portRe finds the port of an address. A server that refused a connection on port 443 would pass for one that
	// refused the request, and would not be tried again.
	portRe = regexp.MustCompile(`(//[^\s/"]*|\.\d+|\]):\d+`)
)

var nonRetryableHints = []string{
	"unauthorized", "forbidden", "not found", "bad request",
	"invalid_grant", "invalid request", "unprocessable",
	"executable file not found", "no such file", "command not found",
	"unsupported protocol version",
}

// classifyCall classifies the failure of a tool call. A server that answers 404 did not take it.
func classifyCall(err error, httpStatus int) error {
	err = classify(err)
	if te, ok := err.(*MCPTransportError); ok && httpStatus == http.StatusNotFound {
		te.unsent = true
	}
	return err
}

func classify(err error) error {
	if err == nil {
		return nil
	}
	if te, ok := err.(*MCPTransportError); ok {
		return te
	}
	msg := err.Error()
	low := strings.ToLower(msg)

	code := -1
	retryable := true
	if m := httpStatusRe.FindString(portRe.ReplaceAllString(msg, "$1")); m != "" {
		fmt.Sscanf(m, "%d", &code)
		if code >= 400 && code < 500 && code != 408 && code != 429 {
			retryable = false
		}
	}
	for _, h := range nonRetryableHints {
		if strings.Contains(low, h) {
			retryable = false
			break
		}
	}
	return &MCPTransportError{Message: msg, Code: code, Retryable: retryable, Cause: err}
}
