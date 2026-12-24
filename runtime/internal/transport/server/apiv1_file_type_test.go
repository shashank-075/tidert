package server

import "testing"

func TestV1FileType_CodeIsTextOnEveryMachine(t *testing.T) {
	for name, want := range map[string]string{
		"src/index.ts":   "text/typescript",
		"App.tsx":        "text/typescript",
		"lib/x.mts":      "text/typescript",
		"Button.jsx":     "text/javascript",
		"main.go":        "text/x-go",
		"lib.rs":         "text/x-rust",
		"Page.vue":       "text/x-vue",
		"Cargo.lock":     "text/plain",
		".env":           "text/plain",
		"Dockerfile":     "text/x-dockerfile",
		"Makefile":       "text/x-makefile",
		"config.YAML":    "application/yaml",
		"logo.png":       "image/png",
		"notes.unknown7": "application/octet-stream",
	} {
		if got := v1FileType(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}
