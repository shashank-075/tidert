package compiler_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tidert/tidert/runtime/internal/application/compiler/catalog"
	"github.com/tidert/tidert/runtime/internal/application/compiler/diagnostic"
	"github.com/tidert/tidert/runtime/internal/platform/hostenv"
)

func TestStrictMode_CatchesMissingEnvVar(t *testing.T) {
	hostenv.Allow(true, nil)
	t.Cleanup(func() { hostenv.Allow(false, nil) })
	fixPath := filepath.Join("testdata", "invalid_strict", "missing_env_var")
	envName := "THIS_ENV_VAR_DOES_NOT_EXIST_TIDE_STRICT_TEST"

	if _, ok := os.LookupEnv(envName); ok {
		t.Skipf("test prerequisite : %s must be unset", envName)
	}

	t.Run("lenient_compiles_clean", func(t *testing.T) {
		c := newCompilerForFixtures(t)
		res, err := c.Compile(fixPath)
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		if !res.OK() {
			t.Errorf("lenient compile produced errors: %s",
				formatDiags(res.Diagnostics))
		}
	})

	t.Run("strict_emits_DGT_E0201", func(t *testing.T) {
		c := newCompilerForFixtures(t)
		c.Strict = true
		res, err := c.Compile(fixPath)
		if err != nil {
			t.Fatalf("strict compile: %v", err)
		}
		if res.OK() {
			t.Fatal("strict mode must reject manifest with missing env var")
		}
		found := false
		for _, d := range res.Diagnostics.Errors() {
			if d.Code == diagnostic.CodeMissingEnvVar {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected TRT-E0201 (CodeMissingEnvVar) in strict mode, got:\n%s",
				formatDiags(res.Diagnostics))
		}
	})

	t.Run("strict_passes_when_env_set", func(t *testing.T) {
		t.Setenv(envName, "fake-value")
		c := newCompilerForFixtures(t)
		c.Strict = true
		res, err := c.Compile(fixPath)
		if err != nil {
			t.Fatalf("strict compile: %v", err)
		}
		if !res.OK() {
			t.Errorf("strict mode with env set should compile clean:\n%s",
				formatDiags(res.Diagnostics))
		}
	})

	_ = catalog.DirSource{}
}
