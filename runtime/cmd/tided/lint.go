package main

import (
	"fmt"
	"io"
	"os"

	"github.com/tidert/tidert/runtime/internal/application/compiler"
	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/platform/config"
	"github.com/tidert/tidert/runtime/internal/platform/hostenv"
	"github.com/tidert/tidert/runtime/pkg/module"
)

func runLintCommand(cfgPath string, args []string) {
	os.Exit(runLint(cfgPath, args, os.Stdout, os.Stderr))
}

func runLint(cfgPath string, args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] == "-h" || args[0] == "--help" || args[0] == "-help" {
		fmt.Fprintln(stderr, "usage: tided lint <app folder or app.yaml>")
		return 2
	}
	cfg := config.Defaults()
	if _, err := os.Stat(cfgPath); err == nil {
		loaded, err := config.Load(cfgPath)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		cfg = *loaded
	}
	hostenv.Allow(cfg.Apps.Env.All, cfg.Apps.Env.Allow)
	c := compiler.New().WithSources(catalog.RegistrySource{Registry: module.Default})
	res, err := c.Compile(args[0])
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	diagnostic.FormatBag(stderr, res.Diagnostics, diagnostic.DefaultFormatOptions())
	if !res.OK() {
		return 1
	}
	fmt.Fprintf(stdout, "OK: app %q (version %s), %d agent(s)\n", res.Definition.App.AppID, res.Definition.App.Version, len(res.Definition.Agents))
	return 0
}
