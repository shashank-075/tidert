package toolmw

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

func TestAudit_RedactsSecretsInParamsErrorsAndResults(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	mw, err := newAudit(map[string]any{"log_params": true, "log_result": true}, Deps{Logger: logger})
	if err != nil {
		t.Fatal(err)
	}

	call := CallContext{
		AppID:     "app1",
		SessionID: "s1",
		ModuleID:  "http",
		ToolName:  "get",
		Params:    []byte(`{"url":"https://api.test/data?token=tok_secret_999","api_key":"sk-live-abcdef1234567890"}`),
	}
	_, _ = mw.Handle(context.Background(), call, func(_ context.Context, _ CallContext) (tool.Result, error) {
		return okRes("Authorization: Bearer dk_secret_token_value_12345"), nil
	})
	_, _ = mw.Handle(context.Background(), call, func(_ context.Context, _ CallContext) (tool.Result, error) {
		return tool.Result{}, errors.New("connect postgres://admin:dbpass123@host:5432/db failed")
	})

	logged := buf.String()
	for _, secret := range []string{"tok_secret_999", "sk-live-abcdef1234567890", "dk_secret_token_value_12345", "dbpass123"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("audit log leaked secret %q in:\n%s", secret, logged)
		}
	}
}
