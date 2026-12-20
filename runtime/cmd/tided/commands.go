package main

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

type extraCommand struct {
	summary string
	run     func(args []string, stdout, stderr io.Writer) int
}

var extraCommands = map[string]extraCommand{}

func registerCommand(name, summary string, run func(args []string, stdout, stderr io.Writer) int) {
	extraCommands[name] = extraCommand{summary: summary, run: run}
}

func extraCommandNames() []string {
	names := make([]string, 0, len(extraCommands))
	for n := range extraCommands {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func commandNames() []string {
	return append([]string{"install", "uninstall", "start", "stop", "restart", "status", "run", "key", "lint", "replay"}, extraCommandNames()...)
}

func extraCommandsUsage() string {
	var b strings.Builder
	for _, n := range extraCommandNames() {
		fmt.Fprintf(&b, "  %-19s %s\n", n, extraCommands[n].summary)
	}
	return b.String()
}
