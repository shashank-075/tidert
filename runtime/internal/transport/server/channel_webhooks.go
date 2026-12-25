package server

import (
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"

	"github.com/go-chi/chi/v5"
)

func (d *Daemon) mountChannelWebhooks(r chi.Router) {
	r.With(d.panicRecoverer).Handle("/channels/*", d.channelWebhooks())
}

// channelWebhooks passes /channels/ on to the background service: the posts of the platforms, and the files an app's
// server fetches. Each channel checks who calls. Nothing else of that service is reachable from here.
func (d *Daemon) channelWebhooks() http.HandlerFunc {
	if d.cfg == nil || d.cfg.Background.OpsURL == "" {
		return http.NotFound
	}
	to, err := url.Parse(strings.TrimRight(d.cfg.Background.OpsURL, "/"))
	if err != nil {
		d.logger.Error("channels: background.ops_url is not an address", slog.String("err", err.Error()))
		return http.NotFound
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = transport.MaxIdleConns
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(to)
			r.SetXForwarded()
			// A browser's session with the runtime is not the channel's business.
			r.Out.Header.Del("Cookie")
		},
		// The platform sends its post again after a 503.
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				d.logger.Warn("channels: the background service does not answer", slog.String("err", err.Error()))
			}
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusServiceUnavailable)
		},
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !d.channelPluginsOn() || !underChannels(r.URL.Path) {
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}
}

// underChannels refuses "/channels/../ops", which would leave the channels.
func underChannels(p string) bool {
	clean := path.Clean(p)
	return strings.HasPrefix(clean, "/channels/") && clean == strings.TrimSuffix(p, "/")
}
