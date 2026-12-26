#!/bin/sh
set -eu
out=/usr/share/nginx/html/config.json
vars="GATEWAY_URL BRAND_NAME BRAND_TAGLINE BRAND_LOGO_URL BRAND_FAVICON_URL BRAND_ACCENT BRAND_DOCS_URL AUTH_ADMIN_KEY OIDC_ISSUER OIDC_CLIENT_ID OIDC_SCOPES OIDC_AUDIENCE OIDC_LABEL"
set_any=""
for v in $vars; do
  eval "val=\${$v:-}"
  [ -n "$val" ] && set_any=1
done
[ -z "$set_any" ] && exit 0
if [ ! -w "$out" ] && [ -e "$out" ]; then
  echo "config-from-env: $out is read-only, keeping it" >&2
  exit 0
fi
j() { printf '%s' "$1" | tr -d '\000-\037' | sed 's/\\/\\\\/g; s/"/\\"/g'; }
admin_key=true
case "${AUTH_ADMIN_KEY:-}" in false|0|no|off) admin_key=false ;; esac
oidc=""
if [ -n "${OIDC_ISSUER:-}" ] && [ -n "${OIDC_CLIENT_ID:-}" ]; then
  oidc=$(printf ', "oidc": {"issuer": "%s", "client_id": "%s", "scopes": "%s", "audience": "%s", "label": "%s"}' \
    "$(j "$OIDC_ISSUER")" "$(j "$OIDC_CLIENT_ID")" "$(j "${OIDC_SCOPES:-openid profile email}")" "$(j "${OIDC_AUDIENCE:-}")" "$(j "${OIDC_LABEL:-}")")
fi
printf '{\n  "gateway_url": "%s",\n  "brand": {"name": "%s", "tagline": "%s", "logo_url": "%s", "favicon_url": "%s", "accent": "%s", "docs_url": "%s"},\n  "auth": {"admin_key": %s%s}\n}\n' \
  "$(j "${GATEWAY_URL:-}")" "$(j "${BRAND_NAME:-TideRT}")" "$(j "${BRAND_TAGLINE:-Gateway}")" \
  "$(j "${BRAND_LOGO_URL:-}")" "$(j "${BRAND_FAVICON_URL:-}")" "$(j "${BRAND_ACCENT:-}")" "$(j "${BRAND_DOCS_URL:-}")" "$admin_key" "$oidc" > "$out"
echo "config-from-env: wrote $out for ${BRAND_NAME:-TideRT}" >&2
