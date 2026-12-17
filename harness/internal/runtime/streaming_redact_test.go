package runtime

import (
	"strings"
	"testing"
)

func TestExtractStreamDetail_RedactsSecrets(t *testing.T) {
	cases := []struct {
		prefix     string
		forbidden  string
		mustAppear string
	}{
		{
			prefix:     `{"url":"https://api.example.com/v1/items?api_key=supersecret123&limit=5"}`,
			forbidden:  "supersecret123",
			mustAppear: "api_key=[REDACTED]",
		},
		{
			prefix:     `{"command":"curl -H 'Authorization: Bearer sk-proj-1234567890abcdef' https://api.openai.com"}`,
			forbidden:  "sk-proj-1234567890abcdef",
			mustAppear: "Bearer [REDACTED]",
		},
		{
			prefix:     `{"url":"postgres://dbuser:s3cr3tPass@db.internal:5432/prod"}`,
			forbidden:  "s3cr3tPass",
			mustAppear: "postgres://[REDACTED]@db.internal:5432/prod",
		},
	}
	for _, tc := range cases {
		got := extractStreamDetail(tc.prefix)
		if strings.Contains(got, tc.forbidden) {
			t.Fatalf("secret %q leaked in stream detail %q", tc.forbidden, got)
		}
		if !strings.Contains(got, tc.mustAppear) {
			t.Fatalf("expected %q in stream detail, got %q", tc.mustAppear, got)
		}
	}
}
