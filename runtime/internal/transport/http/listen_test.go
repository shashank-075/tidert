package http

import (
	"bytes"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
)

func TestStart_APortInUseSaysHowToMoveAndNeverClaimsToListen(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	var logs bytes.Buffer
	s := New(Options{Addr: taken.Addr().String()}, slog.New(slog.NewTextHandler(io.MultiWriter(&logs), nil)))
	err = s.Start()
	if err == nil || !strings.Contains(err.Error(), "already in use") || !strings.Contains(err.Error(), "TIDE_SERVER__PORT") {
		t.Fatalf("the error tells what to do: %v", err)
	}
	if strings.Contains(logs.String(), "http: listening") {
		t.Fatalf("the log said listening on a port it never got:\n%s", logs.String())
	}
}
