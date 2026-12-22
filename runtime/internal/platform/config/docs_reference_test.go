package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func settingPaths(tp reflect.Type, prefix string, out *[]string) {
	for i := 0; i < tp.NumField(); i++ {
		f := tp.Field(i)
		tag := strings.Split(f.Tag.Get("koanf"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}
		p := tag
		if prefix != "" {
			p = prefix + "." + tag
		}
		ft := f.Type
		if ft.Kind() == reflect.Ptr {
			ft = ft.Elem()
		}
		switch {
		case ft.Kind() == reflect.Struct && ft.String() != "time.Duration":
			settingPaths(ft, p, out)
		case ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Struct:
			settingPaths(ft.Elem(), p+"[]", out)
		case ft.Kind() == reflect.Map && ft.Elem().Kind() == reflect.Struct:
			settingPaths(ft.Elem(), p+".<name>", out)
		default:
			*out = append(*out, p)
		}
	}
}

func TestEverySettingIsInTheReference(t *testing.T) {
	page := filepath.Join("..", "..", "..", "..", "docs-site", "docs", "deployment", "runtime-config.md")
	raw, err := os.ReadFile(page)
	if err != nil {
		t.Skipf("reference page not found: %v", err)
	}
	doc := string(raw)
	var paths []string
	settingPaths(reflect.TypeOf(Config{}), "", &paths)
	if len(paths) < 100 {
		t.Fatalf("found only %d settings: the walk is broken", len(paths))
	}
	for _, p := range paths {
		if !strings.Contains(doc, "`"+p+"`") {
			t.Errorf("%s is a setting of config.yaml but %s does not describe it", p, page)
		}
	}
}
