package mcp

import (
	"strings"
	"testing"
)

func TestWrapPython_SkipsNonPython(t *testing.T) {
	cmd, args := wrapPython("npx", []string{"-y", "@x/server"})
	if cmd != "npx" || len(args) != 2 {
		t.Fatalf("npx must not be wrapped: %s %v", cmd, args)
	}
}

func TestWrapPython_Idempotent(t *testing.T) {
	cmd, args := wrapPython("python", []string{"/x/sdk_fix_wrapper.py", "server.py"})
	if cmd != "python" || args[0] != "/x/sdk_fix_wrapper.py" {
		t.Fatalf("already-wrapped command must be untouched: %s %v", cmd, args)
	}
}

func TestIsPythonCommand(t *testing.T) {
	cases := map[string]bool{"python": true, "python3": true, "python3.11": true, "node": false, "npx": false, "uvx": false}
	for in, want := range cases {
		if got := isPythonCommand(in); got != want {
			t.Errorf("isPythonCommand(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestWrapPython_InterpreterOptionsStayBeforeTheWrapper(t *testing.T) {
	w := ensureWrapper()
	if w == "" {
		t.Skip("no wrapper")
	}
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"server.py", "--port", "1"}, []string{w, "server.py", "--port", "1"}},
		{[]string{"-I", "server.py"}, []string{"-I", w, "server.py"}},
		{[]string{"-u", "-X", "dev", "server.py", "-v"}, []string{"-u", "-X", "dev", w, "server.py", "-v"}},
		{[]string{"-m", "my_mcp_server"}, []string{"-m", "my_mcp_server"}},
		{[]string{"-u", "-m", "my_mcp_server"}, []string{"-u", "-m", "my_mcp_server"}},
		{[]string{"-c", "print(1)"}, []string{"-c", "print(1)"}},
	}
	for _, c := range cases {
		cmd, got := wrapPython("python3", c.args)
		if cmd != "python3" || strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("wrapPython(python3, %v) = %s %v, want %v", c.args, cmd, got, c.want)
		}
	}
}
