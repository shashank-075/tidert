package mcp

import (
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"github.com/tidert/tidert/runtime/internal/application/compiler/schema"
)

const (
	smitheryConnectBase = "https://api.smithery.ai/connect"
	smitheryProxyBase   = "https://server.smithery.ai"
)

var standardKeys = map[string]bool{
	"transport": true, "command": true, "args": true, "env": true, "url": true,
	"headers": true, "timeout": true, "buffer_size": true, "auth": true,
	"examples": true, "rate_limit_rpm": true, "via": true,
	"smithery_key": true, "smithery_namespace": true, "smithery_slug": true,
}

func resolveSmithery(id string, sc schema.MCPServerConfig) (connectSpec, error) {
	key := sc.SmitheryKey
	if key == "" {
		return connectSpec{}, fmt.Errorf("mcp: server %q uses via:smithery but no smithery_key", id)
	}
	slug := sc.SmitherySlug
	if slug == "" {
		slug = id
	}

	var endpoint string
	if sc.SmitheryNS != "" {
		endpoint = fmt.Sprintf("%s/%s/%s/mcp", smitheryConnectBase, sc.SmitheryNS, id)
	} else {
		endpoint = fmt.Sprintf("%s/%s/mcp", smitheryProxyBase, slug)
	}

	cfg := map[string]string{}
	for k, v := range sc.Extra {
		if standardKeys[k] {
			continue
		}
		cfg[k] = fmt.Sprintf("%v", v)
	}
	if len(cfg) > 0 {
		b, err := json.Marshal(cfg)
		if err != nil {
			return connectSpec{}, err
		}
		endpoint = endpoint + "?config=" + url.QueryEscape(string(b))
	}

	timeout := defaultTimeout
	if sc.Timeout > 0 {
		timeout = time.Duration(sc.Timeout * float64(time.Second))
	}
	return connectSpec{
		Transport: "streamable_http",
		URL:       endpoint,
		Headers:   map[string]string{"Authorization": "Bearer " + key},
		Timeout:   timeout,
	}, nil
}
