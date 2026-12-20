package server

import "testing"

func TestWebhookTarget_APathNeverLeadsToAnotherHost(t *testing.T) {
	base := "http://127.0.0.1:8001"
	for _, p := range []string{"/hook/app/token", "/hook/app/token?x=1", "/a/../b"} {
		if got, ok := webhookTarget(base, p); !ok || got[:len(base)] != base {
			t.Errorf("%q is a path of the webhook server, got %q %v", p, got, ok)
		}
	}
	for _, p := range []string{"@169.254.169.254/latest/meta-data", "//evil.example/x", "evil", ".evil.example/", ":9000@evil.example/", "", "/x\n"} {
		if got, ok := webhookTarget(base, p); ok {
			t.Errorf("%q reaches %q", p, got)
		}
	}
}
