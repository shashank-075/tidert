package dashboardui

import (
	"embed"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
)

const Prefix = "/dashboard"

//go:embed all:dist
var embedded embed.FS

const csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; font-src 'self' data:; connect-src 'self' https:; frame-ancestors 'none'; base-uri 'self'; object-src 'none'; form-action 'self'"

const defaultConfig = `{"gateway_url":"","brand":{"name":"Gateway","tagline":"Administration"},"auth":{"admin_key":true}}`

type Options struct {
	ConfigFile string
	Files      fs.FS
}

func Built() bool {
	_, err := fs.Stat(sub(embedded), "index.html")
	return err == nil
}

func sub(f embed.FS) fs.FS {
	s, err := fs.Sub(f, "dist")
	if err != nil {
		return f
	}
	return s
}

func Handler(opts Options) http.Handler {
	files := opts.Files
	if files == nil {
		files = sub(embedded)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, Prefix)
		if rest == "" {
			http.Redirect(w, r, Prefix+"/", http.StatusMovedPermanently)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		name := strings.TrimPrefix(path.Clean(rest), "/")
		if name == "config.json" {
			serveConfig(w, opts.ConfigFile)
			return
		}
		if name == "" || name == "." {
			name = "index.html"
		}
		if strings.HasPrefix(name, "assets/") {
			if serveFile(w, r, files, name, "public, max-age=31536000, immutable") {
				return
			}
			http.NotFound(w, r)
			return
		}
		if name != "index.html" && serveFile(w, r, files, name, "no-cache") {
			return
		}
		if !serveFile(w, r, files, "index.html", "no-cache") {
			h.Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("This gateway was built without its dashboard. The release binaries include it.\n"))
		}
	})
}

func serveFile(w http.ResponseWriter, r *http.Request, files fs.FS, name, cache string) bool {
	if name == ".keep" {
		return false
	}
	st, err := fs.Stat(files, name)
	if err != nil || st.IsDir() {
		return false
	}
	w.Header().Set("Cache-Control", cache)
	http.ServeFileFS(w, r, files, name)
	return true
}

func serveConfig(w http.ResponseWriter, file string) {
	body := []byte(defaultConfig)
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			http.Error(w, "the dashboard configuration file cannot be read", http.StatusInternalServerError)
			return
		}
		body = b
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}
