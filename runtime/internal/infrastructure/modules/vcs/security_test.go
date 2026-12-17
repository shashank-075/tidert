package vcs

import "testing"

func TestValidateGitArgs_BlocksSandboxEscapesAndAllowsNormalWorkflows(t *testing.T) {
	for _, bad := range [][]string{
		{"-c", "core.sshCommand=id", "fetch"},
		{"fetch", "--upload-pack=/bin/sh"},
		{"status", "-C/etc"},
		{"clone", "ext::sh -c id"},
		{"fetch", "file:///etc/passwd"},
		{"add", ".tide/settings.yaml"},
		{"add", ".appdb/app.sqlite"},
		{"config", "core.hooksPath", "/tmp"},
	} {
		if msg := validateGitArgs(bad); msg == "" {
			t.Errorf("expected dangerous git args %v to be refused", bad)
		}
	}

	for _, ok := range [][]string{
		{"status"},
		{"diff", "--staged"},
		{"commit", "-m", "clean message"},
		{"push", "origin", "main"},
		{"remote", "add", "origin", "https://github.com/org/repo.git"},
	} {
		if msg := validateGitArgs(ok); msg != "" {
			t.Errorf("legitimate git args %v refused: %s", ok, msg)
		}
	}
}
