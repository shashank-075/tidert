package gitrepo

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tidert/tidert/runtime/internal/platform/brand"
)

var CommandRunner func(ctx context.Context, workdir string, network bool, args, env []string) (*exec.Cmd, func(), error)

var safeGitEnvAllow = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true,
	"LANG": true, "LC_ALL": true, "LC_CTYPE": true, "TERM": true,
	"TMPDIR": true, "TZ": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
	"SYSTEMROOT": true, "WINDIR": true, "COMSPEC": true, "PATHEXT": true,
	"TEMP": true, "TMP": true, "USERPROFILE": true,
}

func filteredGitEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if ok && safeGitEnvAllow[strings.ToUpper(k)] {
			out = append(out, kv)
		}
	}
	return out
}

func gitNeedsNetwork(args []string) bool {
	for _, a := range args {
		switch strings.ToLower(strings.TrimSpace(a)) {
		case "fetch", "pull", "push", "ls-remote", "clone":
			return true
		}
	}
	return false
}

func RunGit(ctx context.Context, workdir, token string, args []string) (string, error) {
	gitDir := filepath.Join(workdir, ".git")
	ensureExclude(gitDir)

	cfgPairs := [][2]string{
		{"core.hooksPath", "/dev/null"},
		{"core.fsmonitor", "false"},
		{"core.sshCommand", "false"},
		{"protocol.allow", "never"},
		{"protocol.https.allow", "always"},
	}
	if token != "" {
		hdr := "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
		cfgPairs = append(cfgPairs, [2]string{"http.https://github.com/.extraheader", hdr})
	}

	authorName, authorEmail := brand.GitAuthor()
	env := filteredGitEnv()
	env = append(env,
		"GIT_DIR="+gitDir,
		"GIT_WORK_TREE="+workdir,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=true",
		"SSH_ASKPASS=true",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME="+authorName, "GIT_AUTHOR_EMAIL="+authorEmail,
		"GIT_COMMITTER_NAME="+authorName, "GIT_COMMITTER_EMAIL="+authorEmail,
		"GIT_CONFIG_COUNT="+strconv.Itoa(len(cfgPairs)),
	)
	for i, kv := range cfgPairs {
		idx := strconv.Itoa(i)
		env = append(env, "GIT_CONFIG_KEY_"+idx+"="+kv[0], "GIT_CONFIG_VALUE_"+idx+"="+kv[1])
	}

	var cmd *exec.Cmd
	release := func() {}
	if CommandRunner != nil {
		var err error
		cmd, release, err = CommandRunner(ctx, workdir, gitNeedsNetwork(args), args, env)
		if err != nil {
			return "", err
		}
	} else {
		if m := strings.ToLower(strings.TrimSpace(os.Getenv("TIDE_SANDBOX"))); m != "" && m != "none" && m != "off" && m != "0" && m != "false" && m != "no" {
			return "", errors.New("git commands disabled: sandbox runner is not wired")
		}
		cmd = exec.CommandContext(ctx, "git", args...)
		cmd.Dir = workdir
		cmd.Env = env
	}
	defer release()

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := buf.String()
	if token != "" {
		out = strings.ReplaceAll(out, token, "[REDACTED]")
	}
	if err != nil {
		if out == "" {
			return out, fmt.Errorf("git %v: %w", args, err)
		}
		return out, fmt.Errorf("git exited with error: %s", out)
	}
	return out, nil
}
