package gitrepo

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	fastGitBinOnce sync.Once
	fastGitBinPath string

	fastGitExcludesOnce sync.Once
	fastGitExcludesPath string
)

func resolveFastGitBin() string {
	fastGitBinOnce.Do(func() {
		if p, err := exec.LookPath("git"); err == nil {
			fastGitBinPath = p
		}
	})
	return fastGitBinPath
}

func canUseFastGitCLI() bool {
	if m := strings.ToLower(strings.TrimSpace(os.Getenv("TIDE_SANDBOX"))); m != "" &&
		m != "none" && m != "off" && m != "0" && m != "false" && m != "no" {
		return false
	}
	return resolveFastGitBin() != ""
}

func defaultFastGitExcludesFile() string {
	fastGitExcludesOnce.Do(func() {
		var b strings.Builder
		for _, dir := range defaultExcludedDirNames {
			b.WriteString(dir)
			b.WriteString("/\n")
		}
		target := filepath.Join(os.TempDir(), "tidert-git-default-excludes-v1")
		if err := os.WriteFile(target, []byte(b.String()), 0o644); err == nil {
			fastGitExcludesPath = target
		}
	})
	return fastGitExcludesPath
}

func isHex40(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < 40; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func fastGitHeadSHA(gitDir string) (sha string, unborn bool, ok bool) {
	raw, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil || len(raw) == 0 || len(raw) > 256 || bytes.IndexByte(raw, 0) >= 0 {
		return "", false, false
	}
	line := strings.TrimSpace(string(raw))
	if isHex40(line) {
		return strings.ToLower(line), false, true
	}
	ref, isRef := strings.CutPrefix(line, "ref:")
	if !isRef {
		return "", false, false
	}
	ref = strings.TrimSpace(ref)
	if !strings.HasPrefix(ref, "refs/") || strings.Contains(ref, "..") {
		return "", false, false
	}
	loosePath := filepath.Join(gitDir, filepath.FromSlash(ref))
	if refRaw, rerr := os.ReadFile(loosePath); rerr == nil {
		cand := strings.TrimSpace(string(refRaw))
		if isHex40(cand) {
			return strings.ToLower(cand), false, true
		}
		return "", false, false
	}
	if packed, perr := os.Open(filepath.Join(gitDir, "packed-refs")); perr == nil {
		defer packed.Close()
		sc := bufio.NewScanner(packed)
		for sc.Scan() {
			row := strings.TrimSpace(sc.Text())
			if row == "" || row[0] == '#' || row[0] == '^' {
				continue
			}
			fields := strings.Fields(row)
			if len(fields) >= 2 && fields[1] == ref && isHex40(fields[0]) {
				return strings.ToLower(fields[0]), false, true
			}
		}
	}
	return "", true, true
}

func fastGitEnv() []string {
	env := filteredGitEnv()
	return append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+os.DevNull,
	)
}

func resolveSymlinkOrClean(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil && real != "" {
		return real
	}
	return filepath.Clean(p)
}

func fastGitChanges(gitDir, workdir string) ([]Change, bool) {
	if !canUseFastGitCLI() {
		return nil, false
	}
	if _, _, ok := fastGitHeadSHA(gitDir); !ok {
		return nil, false
	}
	gitBin := resolveFastGitBin()
	realWorkdir := resolveSymlinkOrClean(workdir)
	realGitDir := resolveSymlinkOrClean(gitDir)

	args := []string{
		"--no-optional-locks",
		"--git-dir", realGitDir,
		"--work-tree", realWorkdir,
		"-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.fsmonitor=false",
		"-c", "core.quotepath=false",
	}
	if ex := defaultFastGitExcludesFile(); ex != "" {
		args = append(args, "-c", "core.excludesFile="+ex)
	}
	args = append(args, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--no-renames")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, gitBin, args...)
	cmd.Dir = realWorkdir
	cmd.Env = fastGitEnv()

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, false
	}

	raw := stdout.String()
	if raw == "" {
		return []Change{}, true
	}

	tokens := strings.Split(raw, "\x00")
	out := make([]Change, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if len(tok) < 4 || tok[2] != ' ' {
			continue
		}
		x, y := tok[0], tok[1]
		rel := filepath.ToSlash(tok[3:])
		if x == 'R' || x == 'C' || y == 'R' || y == 'C' {
			i++
		}
		if x == '!' || y == '!' || (x == ' ' && y == ' ') {
			continue
		}
		if skipPath(rel) {
			continue
		}
		staged := x != ' ' && x != '?' && y == ' '
		var status string
		if x == '?' && y == '?' {
			status = "added"
		} else if y != ' ' {
			status = porcelainByteToStatus(y)
		} else {
			status = porcelainByteToStatus(x)
		}
		out = append(out, Change{
			Path:   rel,
			Status: status,
			Staged: staged,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, true
}

func porcelainByteToStatus(c byte) string {
	switch c {
	case '?', 'A':
		return "added"
	case 'D':
		return "deleted"
	case 'R':
		return "renamed"
	case 'C':
		return "copied"
	default:
		return "modified"
	}
}

func fastGitHeadPathExists(gitDir, rel string) (exists bool, ok bool) {
	if !canUseFastGitCLI() {
		return false, false
	}
	_, unborn, headOK := fastGitHeadSHA(gitDir)
	if !headOK {
		return false, false
	}
	if unborn {
		return false, true
	}
	gitBin := resolveFastGitBin()
	realGitDir := resolveSymlinkOrClean(gitDir)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(
		ctx,
		gitBin,
		"--no-optional-locks",
		"--git-dir", realGitDir,
		"cat-file", "-t", "HEAD:"+filepath.ToSlash(rel),
	)
	cmd.Env = fastGitEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errMsg := stderr.String()
		if strings.Contains(errMsg, "Not a valid object name") ||
			strings.Contains(errMsg, "does not exist in") ||
			strings.Contains(errMsg, "exists on disk, but not in") {
			return false, true
		}
		return false, false
	}
	return strings.TrimSpace(stdout.String()) == "blob", true
}

func fastGitHeadBlob(gitDir, rel string) (content string, exists bool, isBin bool, tooLarge bool, ok bool) {
	if !canUseFastGitCLI() {
		return "", false, false, false, false
	}
	_, unborn, headOK := fastGitHeadSHA(gitDir)
	if !headOK {
		return "", false, false, false, false
	}
	if unborn {
		return "", false, false, false, true
	}
	gitBin := resolveFastGitBin()
	realGitDir := resolveSymlinkOrClean(gitDir)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	cmd := exec.CommandContext(
		ctx,
		gitBin,
		"--no-optional-locks",
		"--git-dir", realGitDir,
		"cat-file", "blob", "HEAD:"+filepath.ToSlash(rel),
	)
	cmd.Env = fastGitEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", false, false, false, false
	}
	if err := cmd.Start(); err != nil {
		return "", false, false, false, false
	}

	readText, binFlag, largeFlag, readErr := readBoundedReader(stdoutPipe, -1)
	if binFlag || largeFlag {
		_ = stdoutPipe.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", true, binFlag, largeFlag, true
	}
	waitErr := cmd.Wait()
	if waitErr != nil {
		errMsg := stderr.String()
		if strings.Contains(errMsg, "Not a valid object name") ||
			strings.Contains(errMsg, "does not exist in") ||
			strings.Contains(errMsg, "exists on disk, but not in") {
			return "", false, false, false, true
		}
		return "", false, false, false, false
	}
	if readErr != nil {
		return "", false, false, false, false
	}
	return readText, true, false, false, true
}
