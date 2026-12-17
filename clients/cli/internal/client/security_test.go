package client_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tidert/tidert/clients/cli/internal/client"
)

func TestSecurity_RefusesCleartextRemoteHTTPByDefault(t *testing.T) {
	t.Setenv("TIDE_INSECURE_HTTP", "")
	if _, err := client.New(client.Options{BaseURL: "http://remote.example.com:8000"}); err == nil {
		t.Fatal("expected cleartext http:// to remote host to be refused")
	}
	if _, err := client.NewRealtime(client.RealtimeOptions{BaseURL: "http://remote.example.com:8000", UserID: "u1"}); err == nil {
		t.Fatal("expected realtime cleartext http:// to remote host to be refused")
	}
	if _, err := client.New(client.Options{BaseURL: "https://remote.example.com"}); err != nil {
		t.Fatalf("expected https:// remote host to succeed: %v", err)
	}
	if _, err := client.New(client.Options{BaseURL: "http://127.0.0.1:8000"}); err != nil {
		t.Fatalf("expected loopback http:// to succeed: %v", err)
	}
	t.Setenv("TIDE_INSECURE_HTTP", "1")
	if _, err := client.New(client.Options{BaseURL: "http://remote.example.com:8000"}); err != nil {
		t.Fatalf("expected explicit TIDE_INSECURE_HTTP=1 override to succeed: %v", err)
	}
}

func TestSecurity_DebugLogPermissionsAndSymlinkRefusal(t *testing.T) {
	home := t.TempDir()
	f, path, err := client.OpenSecureDebugLog(home)
	if err != nil {
		t.Fatalf("OpenSecureDebugLog: %v", err)
	}
	_ = f.Close()
	if strings.HasPrefix(path, os.TempDir()+string(filepath.Separator)+"tide-cli-debug.log") {
		t.Fatalf("debug log must not live in shared /tmp: %s", path)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 permissions on debug log, got %o", fi.Mode().Perm())
		}
		_ = os.Remove(path)
		target := filepath.Join(home, "victim.txt")
		_ = os.WriteFile(target, []byte("keep"), 0o600)
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if _, _, err := client.OpenSecureDebugLog(home); err == nil {
			t.Fatal("expected symlink debug log path to be refused")
		}
	}
}
