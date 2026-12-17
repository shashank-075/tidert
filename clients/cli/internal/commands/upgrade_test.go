package commands

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type testTarEntry struct {
	name     string
	typeflag byte
	mode     int64
	body     string
	linkname string
}

func buildTestTarGz(t *testing.T, entries []testTarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: e.typeflag,
			Mode:     e.mode,
			Size:     int64(len(e.body)),
			Linkname: e.linkname,
		}
		if e.typeflag == tar.TypeDir || e.typeflag == tar.TypeSymlink {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if e.typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestUpgrade_ChecksumAndSafeExtract(t *testing.T) {
	data := buildTestTarGz(t, []testTarEntry{
		{name: "tide-0.4.3/tide", typeflag: tar.TypeReg, mode: 0o4755, body: "binary-bytes"},
	})
	sum := sha256.Sum256(data)
	sumHex := hex.EncodeToString(sum[:])
	asset := "tide-0.4.3-linux-amd64.tar.gz"

	tmp := t.TempDir()
	tarPath := filepath.Join(tmp, asset)
	if err := os.WriteFile(tarPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/checksums-0.4.3.txt", "/checksums.txt":
			_, _ = w.Write([]byte(sumHex + "  " + asset + "\n"))
		case "/bad-checksums.txt":
			_, _ = w.Write([]byte("0000000000000000000000000000000000000000000000000000000000000000  " + asset + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	if err := verifyReleaseChecksum(context.Background(), tarPath, asset, srv.URL+"/checksums-0.4.3.txt", srv.URL+"/checksums.txt"); err != nil {
		t.Fatalf("expected versioned checksum manifest to pass: %v", err)
	}
	if err := verifyReleaseChecksum(context.Background(), tarPath, asset, srv.URL+"/missing.txt", srv.URL+"/checksums.txt"); err != nil {
		t.Fatalf("expected fallback checksum manifest to pass: %v", err)
	}
	if err := verifyReleaseChecksum(context.Background(), tarPath, asset, srv.URL+"/bad-checksums.txt", ""); err == nil {
		t.Fatal("expected tampered checksum to fail")
	}

	dst := filepath.Join(tmp, "out")
	if err := extractTarball(tarPath, dst); err != nil {
		t.Fatalf("extractTarball failed: %v", err)
	}
	extracted := filepath.Join(dst, "tide")
	fi, err := os.Stat(extracted)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode()&os.ModeSetuid != 0 {
		t.Fatalf("expected setuid bit to be stripped, mode=%v", fi.Mode())
	}
}

func TestUpgrade_ExtractBlocksZipSlipAndSymlinks(t *testing.T) {
	tmp := t.TempDir()

	zipSlip := buildTestTarGz(t, []testTarEntry{
		{name: "tide-0.4.3/../../escaped.txt", typeflag: tar.TypeReg, mode: 0o644, body: "pwned"},
	})
	zipSlipPath := filepath.Join(tmp, "zipslip.tar.gz")
	_ = os.WriteFile(zipSlipPath, zipSlip, 0o600)
	if err := extractTarball(zipSlipPath, filepath.Join(tmp, "ver")); err == nil {
		t.Fatal("expected Zip-Slip tar path traversal to fail")
	}

	symTar := buildTestTarGz(t, []testTarEntry{
		{name: "tide-0.4.3/link", typeflag: tar.TypeSymlink, mode: 0o777, linkname: "/etc/passwd"},
	})
	symPath := filepath.Join(tmp, "sym.tar.gz")
	_ = os.WriteFile(symPath, symTar, 0o600)
	if err := extractTarball(symPath, filepath.Join(tmp, "ver2")); err == nil {
		t.Fatal("expected symlink tar entry to be rejected")
	}
}
