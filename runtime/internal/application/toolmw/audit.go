package toolmw

import (
	"context"
	"log/slog"
	"regexp"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/tidert/tidert/runtime/internal/domain/tool"
)

type audit struct {
	logParams bool
	logResult bool
	logger    *slog.Logger

	calls      atomic.Uint64
	errors     atomic.Uint64
	durationMs atomic.Uint64
}

func newAudit(cfg map[string]any, deps Deps) (Middleware, error) {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &audit{
		logParams: cfgBool(cfg, "log_params", false),
		logResult: cfgBool(cfg, "log_result", false),
		logger:    logger,
	}, nil
}

func (a *audit) Name() string { return "audit" }

var (
	auditUserinfoRe = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s"@]+@)`)
	auditQuerySecRe = regexp.MustCompile(`(?i)([?&](?:api[_-]?key|key|token|access_token|refresh_token|secret|password|passwd|sig|signature|auth)=)([^&\s"']+)`)
	auditAuthHdrRe  = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/-]+=*`)
	auditKeyPrefRe  = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{8,}|dk_[A-Za-z0-9_-]{8,}|ghp_[A-Za-z0-9]{12,}|github_pat_[A-Za-z0-9_]{12,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16})\b`)
	auditJSONSecRe  = regexp.MustCompile(`(?i)("(?:password|passwd|secret|token|access_token|refresh_token|api_key|apikey|authorization|dsn)"\s*:\s*")((?:[^"\\]|\\.)*)(")`)
	auditKVSecRe    = regexp.MustCompile(`(?i)((?:--?(?:password|passwd|token|api-key|apikey|secret)|password|passwd|api_key|apikey|secret|access_token)\s*[=:]\s*)([^\s"';&,]+)`)
)

func redactAuditText(s string) string {
	if s == "" {
		return ""
	}
	s = auditUserinfoRe.ReplaceAllString(s, "${1}[REDACTED]@")
	s = auditQuerySecRe.ReplaceAllString(s, "${1}[REDACTED]")
	s = auditAuthHdrRe.ReplaceAllString(s, "$1 [REDACTED]")
	s = auditKeyPrefRe.ReplaceAllString(s, "[REDACTED]")
	s = auditJSONSecRe.ReplaceAllString(s, "${1}[REDACTED]${3}")
	s = auditKVSecRe.ReplaceAllString(s, "${1}[REDACTED]")
	return s
}

func (a *audit) Handle(ctx context.Context, cc CallContext, next Next) (tool.Result, error) {
	a.calls.Add(1)
	start := time.Now()
	res, err := next(ctx, cc)
	dur := time.Since(start)
	a.durationMs.Add(uint64(dur.Milliseconds()))

	attrs := []any{
		slog.String("module", cc.ModuleID), slog.String("tool", cc.ToolName),
		slog.String("session", cc.SessionID), slog.Int64("duration_ms", dur.Milliseconds()),
		slog.Bool("ok", err == nil && res.Success),
	}
	if a.logParams {
		attrs = append(attrs, slog.String("params", redactAuditText(string(cc.Params))))
	}
	if err != nil {
		a.errors.Add(1)
		attrs = append(attrs, slog.String("err", redactAuditText(err.Error())))
	} else if !res.Success {
		a.errors.Add(1)
		attrs = append(attrs, slog.String("tool_error", redactAuditText(res.Error)))
	} else if a.logResult {
		attrs = append(attrs, slog.String("result", truncate(redactAuditText(renderResult(res)), 200)))
	}
	a.logger.Info("tool_audit", attrs...)
	return res, err
}

func renderResult(res tool.Result) string {
	switch v := res.Data.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	}
	return ""
}

func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
