package commands

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/creativeprojects/go-selfupdate"
	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"
)

const (
	maxUpgradeArchiveBytes   = 512 << 20
	maxUpgradeExtractedBytes = 1 << 30
	maxUpgradeSingleFile     = 512 << 20
)

func NewUpgrade() *cobra.Command {
	var checkOnly bool
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Check for and apply tide updates",
		Long: "Detect the latest release on GitHub, compare with the installed " +
			"version, download and install the bundle if a newer version is available.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runUpgrade(cmd.Context(), checkOnly)
		},
	}
	cmd.Flags().BoolVarP(&checkOnly, "check", "c", false, "only check for updates, don't install")
	return cmd
}

func runUpgrade(ctx context.Context, checkOnly bool) error {
	current := Version
	if current == "dev" {
		fmt.Println("tide upgrade: development build — skipping update check")
		return nil
	}
	if !strings.HasPrefix(current, "v") {
		current = "v" + current
	}

	repo := selfupdate.NewRepositorySlug("tidert", "tidert")
	latest, found, err := selfupdate.DetectLatest(ctx, repo)
	if err != nil {
		return fmt.Errorf("checking for updates: %w", err)
	}
	if !found {
		fmt.Println("No releases found for tidert/tidert")
		return nil
	}

	latestVer := latest.Version()
	if !strings.HasPrefix(latestVer, "v") {
		latestVer = "v" + latestVer
	}

	cmp := semver.Compare(latestVer, current)
	if cmp <= 0 {
		fmt.Printf("tide %s is up to date\n", Version)
		return nil
	}

	fmt.Printf("Update available: %s → %s\n", Version, latestVer)
	if checkOnly {
		return nil
	}

	versionDir := strings.TrimPrefix(latestVer, "v")
	assetName := fmt.Sprintf("tide-%s-%s-%s.tar.gz", versionDir, runtime.GOOS, runtime.GOARCH)
	downloadURL := fmt.Sprintf("https://github.com/tidert/tidert/releases/download/%s/%s", latestVer, assetName)

	instDir, err := installDir()
	if err != nil {
		return fmt.Errorf("install directory: %w", err)
	}

	tmpDir, err := os.MkdirTemp("", "tide-upgrade-*")
	if err != nil {
		return fmt.Errorf("temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	fmt.Printf("Downloading %s...\n", assetName)
	tarball := filepath.Join(tmpDir, assetName)
	if err := downloadFile(ctx, tarball, downloadURL, maxUpgradeArchiveBytes); err != nil {
		return fmt.Errorf("download: %w", err)
	}

	checksumsURL := fmt.Sprintf("https://github.com/tidert/tidert/releases/download/%s/checksums-%s.txt", latestVer, versionDir)
	fallbackChecksumsURL := fmt.Sprintf("https://github.com/tidert/tidert/releases/download/%s/checksums.txt", latestVer)
	if err := verifyReleaseChecksum(ctx, tarball, assetName, checksumsURL, fallbackChecksumsURL, downloadURL+".sha256"); err != nil {
		return fmt.Errorf("integrity check: %w", err)
	}

	verDir := filepath.Join(instDir, versionDir)
	if err := extractTarball(tarball, verDir); err != nil {
		return fmt.Errorf("extract: %w", err)
	}

	currentLink := filepath.Join(instDir, "current")
	if _, err := os.Lstat(currentLink); err == nil {
		os.Remove(currentLink)
	}
	if runtime.GOOS == "windows" {
		if err := exec.Command("cmd", "/c", "mklink", "/j", currentLink, verDir).Run(); err != nil {
			return fmt.Errorf("junction current: %w", err)
		}
	} else {
		if err := os.Symlink(verDir, currentLink); err != nil {
			return fmt.Errorf("symlink current: %w", err)
		}
	}

	if err := ensureBinLinks(instDir); err != nil {
		return fmt.Errorf("bin links: %w", err)
	}

	fmt.Printf("tide %s installed in %s\n", latestVer, verDir)
	fmt.Println("Binaries updated.")

	restartDaemon()

	return nil
}

func installDir() (string, error) {
	if runtime.GOOS == "windows" {
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			return filepath.Join(local, "tide"), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "tide"), nil
}

func userBinDir() (string, error) {
	if runtime.GOOS == "windows" {
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			return filepath.Join(local, "tide", "bin"), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "bin"), nil
}

func ensureBinLinks(instDir string) error {
	binDir, err := userBinDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return err
	}

	exe := func(name string) string {
		if runtime.GOOS == "windows" {
			return name + ".exe"
		}
		return name
	}

	currentLink := filepath.Join(instDir, "current")
	for _, name := range []string{"tided", "tide", "tide-gateway"} {
		target := filepath.Join(currentLink, exe(name))
		dst := filepath.Join(binDir, exe(name))
		if _, err := os.Stat(target); err != nil {
			continue
		}
		os.Remove(dst)
		if runtime.GOOS == "windows" {
			copyFile(target, dst)
		} else {
			os.Symlink(target, dst)
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

func validateDownloadURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid download url %q", rawURL)
	}
	if strings.EqualFold(u.Scheme, "https") {
		return nil
	}
	if strings.EqualFold(u.Scheme, "http") {
		h := strings.ToLower(u.Hostname())
		if h == "localhost" {
			return nil
		}
		if a, perr := netip.ParseAddr(h); perr == nil && a.Unmap().IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("download url must use https: %q", rawURL)
}

func downloadFile(ctx context.Context, dst, rawURL string, maxBytes int64) error {
	if err := validateDownloadURL(rawURL); err != nil {
		return err
	}
	if maxBytes <= 0 {
		maxBytes = maxUpgradeArchiveBytes
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/octet-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %s", resp.Status)
	}
	n, err := io.Copy(out, io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return err
	}
	if n > maxBytes {
		return errors.New("downloaded archive exceeds maximum allowed size")
	}
	return nil
}

func fetchTextBody(ctx context.Context, rawURL string, maxBytes int64) (string, int, error) {
	if err := validateDownloadURL(rawURL); err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", resp.StatusCode, fmt.Errorf("HTTP %s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return "", resp.StatusCode, err
	}
	if int64(len(b)) > maxBytes {
		return "", resp.StatusCode, errors.New("checksum manifest exceeds maximum size")
	}
	return string(b), resp.StatusCode, nil
}

func parseChecksumForAsset(manifest, assetName string) (string, error) {
	sc := bufio.NewScanner(strings.NewReader(manifest))
	var bareCandidate string
	lineCount := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lineCount++
		fields := strings.Fields(line)
		if len(fields) == 1 && len(fields[0]) == 64 {
			bareCandidate = strings.ToLower(fields[0])
			continue
		}
		if len(fields) >= 2 && len(fields[0]) == 64 {
			name := filepath.Base(strings.TrimPrefix(fields[1], "*"))
			if name == assetName {
				if _, err := hex.DecodeString(fields[0]); err == nil {
					return strings.ToLower(fields[0]), nil
				}
			}
		}
	}
	if lineCount == 1 && bareCandidate != "" {
		if _, err := hex.DecodeString(bareCandidate); err == nil {
			return bareCandidate, nil
		}
	}
	return "", fmt.Errorf("sha256 digest for %s not found in release manifest", assetName)
}

func verifyFileSHA256(path, expectedHex string) error {
	want, err := hex.DecodeString(strings.ToLower(strings.TrimSpace(expectedHex)))
	if err != nil || len(want) != sha256.Size {
		return errors.New("invalid expected sha256 digest")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := h.Sum(nil)
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return fmt.Errorf("sha256 mismatch: got %s, want %s", hex.EncodeToString(got), hex.EncodeToString(want))
	}
	return nil
}

func verifyReleaseChecksum(ctx context.Context, filePath, assetName string, candidateURLs ...string) error {
	var manifest string
	var lastErr error
	for _, u := range candidateURLs {
		if strings.TrimSpace(u) == "" {
			continue
		}
		body, status, err := fetchTextBody(ctx, u, 1<<20)
		if err == nil {
			manifest = body
			lastErr = nil
			break
		}
		lastErr = err
		if status != http.StatusNotFound {
			break
		}
	}
	if lastErr != nil {
		return fmt.Errorf("fetching release checksums: %w", lastErr)
	}
	if manifest == "" {
		return errors.New("no release checksum manifest URL provided")
	}
	expected, err := parseChecksumForAsset(manifest, assetName)
	if err != nil {
		return err
	}
	return verifyFileSHA256(filePath, expected)
}

func extractTarball(src, dst string) error {
	dstClean, err := filepath.Abs(filepath.Clean(dst))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dstClean, 0o755); err != nil {
		return err
	}
	dstPrefix := dstClean + string(filepath.Separator)

	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()

	var totalExtracted int64
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}

		if hdr.Typeflag != tar.TypeDir && hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return fmt.Errorf("unsupported tar entry type %d for %q", hdr.Typeflag, hdr.Name)
		}

		normName := strings.ReplaceAll(hdr.Name, "\\", "/")
		parts := strings.SplitN(strings.TrimPrefix(normName, "./"), "/", 2)
		if len(parts) < 2 || parts[1] == "" {
			continue
		}
		relRaw := parts[1]
		if strings.HasPrefix(relRaw, "/") || filepath.IsAbs(relRaw) {
			return fmt.Errorf("unsafe tar path %q", hdr.Name)
		}
		cleanRel := filepath.Clean(filepath.FromSlash(relRaw))
		if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("tar path traversal refused: %q", hdr.Name)
		}
		fullPath := filepath.Join(dstClean, cleanRel)
		if !strings.HasPrefix(fullPath, dstPrefix) {
			return fmt.Errorf("tar path escapes destination: %q", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if fi, lerr := os.Lstat(fullPath); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("refusing symlink directory target %q", fullPath)
			}
			if err := os.MkdirAll(fullPath, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 || hdr.Size > maxUpgradeSingleFile {
				return fmt.Errorf("tar entry %q exceeds maximum file size", hdr.Name)
			}
			if totalExtracted+hdr.Size > maxUpgradeExtractedBytes {
				return errors.New("archive exceeds maximum total extracted size")
			}
			if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
				return err
			}
			if fi, lerr := os.Lstat(fullPath); lerr == nil {
				if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
					return fmt.Errorf("refusing to overwrite non-regular file %q", fullPath)
				}
			}
			perm := (os.FileMode(hdr.Mode) & 0o755) | 0o600
			of, err := os.OpenFile(fullPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
			if err != nil {
				return err
			}
			limit := int64(maxUpgradeSingleFile) + 1
			if rem := maxUpgradeExtractedBytes - totalExtracted; rem < limit {
				limit = rem + 1
			}
			n, copyErr := io.Copy(of, io.LimitReader(tr, limit))
			closeErr := of.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			totalExtracted += n
			if n > maxUpgradeSingleFile || totalExtracted > maxUpgradeExtractedBytes {
				return errors.New("archive exceeds maximum extracted size")
			}
			if err := os.Chmod(fullPath, perm); err != nil {
				return err
			}
		}
	}
	return nil
}

func restartDaemon() {
	switch runtime.GOOS {
	case "linux":
		out, err := exec.Command("systemctl", "--user", "is-active", "tided").Output()
		if err == nil && strings.TrimSpace(string(out)) == "active" {
			if exec.Command("systemctl", "--user", "restart", "tided").Run() == nil {
				fmt.Println("→ Restarted tided (systemd)")
			}
		}
	case "darwin":
		uid := fmt.Sprintf("%d", os.Getuid())
		svc := "gui/" + uid + "/tided"
		if _, err := exec.Command("launchctl", "print", svc).Output(); err == nil {
			exec.Command("launchctl", "bootout", svc).Run()
			plist := filepath.Join(os.Getenv("HOME"), "Library", "LaunchAgents", "tided.plist")
			if _, err := os.Stat(plist); err == nil {
				if exec.Command("launchctl", "bootstrap", "gui/"+uid, plist).Run() == nil {
					fmt.Println("→ Restarted tided (launchd)")
				}
			}
		}
	case "windows":
		out, _ := exec.Command("sc", "query", "tided").Output()
		if strings.Contains(string(out), "RUNNING") {
			exec.Command("sc", "stop", "tided").Run()
			time.Sleep(2 * time.Second)
			if exec.Command("sc", "start", "tided").Run() == nil {
				fmt.Println("→ Restarted tided (Windows SCM)")
			}
		}
	}
}
