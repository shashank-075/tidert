package expr

import (
	"strings"
	"testing"

	"github.com/tidert/tidert/runtime/internal/platform/hostenv"
)

// {{env.X ?? default}} is documented as the way to make a variable optional: the default applies when X is unset.
func TestFallback_AnUnsetVariableTakesTheDefault(t *testing.T) {
	t.Setenv("TEST_FALLBACK_SET", "observe")
	hostenv.Allow(false, []string{"TEST_FALLBACK_SET", "TEST_FALLBACK_UNSET"})
	t.Cleanup(func() { hostenv.Allow(false, nil) })
	for name, r := range map[string]Resolver{"lenient": EnvResolver(), "strict": StrictEnvResolver()} {
		e := NewEngine()
		e.Register("env", r)
		e.Register("secret", SecretResolver(nil))
		for src, want := range map[string]string{
			"{{env.TEST_FALLBACK_UNSET ?? 'off'}}":                        "off",
			"{{env.TEST_FALLBACK_SET ?? 'off'}}":                          "observe",
			"{{env.TEST_FALLBACK_UNSET ?? env.TEST_FALLBACK_SET ?? 'x'}}": "observe",
			"{{secret.TOKEN ?? 'dev'}}":                                   "{{secret.TOKEN}}",
		} {
			if got, err := e.ResolveString(src); err != nil || got != want {
				t.Errorf("%s: %s = %q, %v; want %q", name, src, got, err, want)
			}
		}
	}
	e := NewEngine()
	e.Register("env", EnvResolver())
	if got, _ := e.ResolveString("{{env.TEST_FALLBACK_UNSET ?? env.TEST_FALLBACK_OTHER}}"); !strings.Contains(got, "TEST_FALLBACK_UNSET") {
		t.Errorf("with no default, the lenient engine keeps the first reference as written: %q", got)
	}
}
