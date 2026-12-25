#!/usr/bin/env bash
#
# install-linux.sh — install gateway-go on a Linux
# VPS. Idempotent: re-running upgrades in place.
#
# Pre-reqs on the target machine:
#   - Linux with systemd
#   - A database for TIDE_GATEWAY_DATABASE_URL (Postgres, or a SQLite path)
#   - Caddy (or nginx) in front for TLS: the gateway serves plain HTTP on
#     127.0.0.1:8002 by default
#
# Usage, with the binary from a release (named tide-gateway there) copied
# next to this script as gateway-go:
#   scp gateway-go deploy/install-linux.sh deploy/systemd/tide-gateway.service root@VPS:/tmp/
#   ssh root@VPS bash /tmp/install-linux.sh
set -euo pipefail

INSTALL_DIR="${INSTALL_DIR:-/opt/tide-gateway}"
ETC_DIR="${ETC_DIR:-/etc/tide}"
LOG_DIR="${LOG_DIR:-/var/log/tide}"
SERVICE_USER="${SERVICE_USER:-tide}"
SERVICE_FILE="/etc/systemd/system/tide-gateway.service"

# Where this script lives — we look for gateway-go + unit file next
# to it, so the script can be dropped into /tmp with the binary.
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

require_root() {
    if [[ ${EUID} -ne 0 ]]; then
        echo "ERROR: must run as root (use sudo)" >&2
        exit 1
    fi
}

create_user() {
    if ! id -u "${SERVICE_USER}" >/dev/null 2>&1; then
        echo "==> creating system user ${SERVICE_USER}"
        useradd --system --no-create-home --shell /usr/sbin/nologin "${SERVICE_USER}"
    else
        echo "==> user ${SERVICE_USER} already exists"
    fi
}

create_dirs() {
    echo "==> creating directories"
    install -d -o root -g "${SERVICE_USER}" -m 0755 "${INSTALL_DIR}"
    install -d -o "${SERVICE_USER}" -g "${SERVICE_USER}" -m 0750 "${LOG_DIR}"
    install -d -o root -g "${SERVICE_USER}" -m 0750 "${ETC_DIR}"
}

install_binary() {
    local src="${SCRIPT_DIR}/gateway-go"
    if [[ ! -x "${src}" ]]; then
        echo "ERROR: gateway-go binary not found at ${src}" >&2
        echo "       Build it on your dev machine with:" >&2
        echo "       GOOS=linux GOARCH=amd64 go build -trimpath -ldflags=\"-s -w\" -pgo=auto -o gateway-go ./cmd/gateway" >&2
        exit 1
    fi
    echo "==> installing gateway-go binary"
    install -m 0755 -o root -g root \
        "${src}" "${INSTALL_DIR}/gateway-go"
}

install_unit() {
    local src="${SCRIPT_DIR}/tide-gateway.service"
    if [[ ! -f "${src}" ]]; then
        # Fall back to deploy/systemd path if running from repo root.
        src="${SCRIPT_DIR}/../deploy/systemd/tide-gateway.service"
    fi
    if [[ ! -f "${src}" ]]; then
        echo "ERROR: systemd unit not found near script" >&2
        exit 1
    fi
    echo "==> installing systemd unit"
    install -m 0644 "${src}" "${SERVICE_FILE}"
}

install_env_template() {
    local target="${ETC_DIR}/gateway.env"
    if [[ -f "${target}" ]]; then
        echo "==> ${target} already exists, NOT overwriting"
        return
    fi
    echo "==> creating env template at ${target}"
    (
        umask 077
        cat >"${target}" <<'EOF'
# gateway-go runtime config. Restart `tide-gateway` after edits.
# Keep this file 0640 owned by root:tide.

# --- bind (loopback by default; terminate TLS via Caddy/nginx in front) ---
TIDE_GATEWAY_ADDR=127.0.0.1:8002

# --- TLS (only if you terminate TLS at the gateway itself; if Caddy
#         is in front, leave these empty)
# TIDE_GATEWAY_TLS_CERT_FILE=/etc/letsencrypt/live/gateway.example.com/fullchain.pem
# TIDE_GATEWAY_TLS_KEY_FILE=/etc/letsencrypt/live/gateway.example.com/privkey.pem

# --- database (your Postgres) ---
TIDE_GATEWAY_DATABASE_URL=postgres://USER:PASS@HOST:5432/tide_auth_prod?ssl=require
# Default: two fifths of what the server accepts, 200 at most.
# TIDE_GATEWAY_DB_MAX_CONNS=

# --- credentials encryption (32 random bytes base64) ---
TIDE_GATEWAY_MASTER_KEY=REPLACE_ME_WITH_32_RANDOM_BYTES_B64URL

# --- auth (JWT verification) ---
TIDE_GATEWAY_AUTH_JWKS_URL=https://auth.example.com/.well-known/jwks.json
TIDE_GATEWAY_AUTH_ISSUER=tide
TIDE_GATEWAY_AUTH_ACCEPT_ISSUERS=["https://auth.example.com"]
GATEWAY_REQUIRE_TOKEN_EXP=true
GATEWAY_ADMIN_REQUIRE_MFA=true

# --- per-IP rate limit (pre-auth) ---
# Flip TIDE_GATEWAY_TRUST_PROXY_HEADERS=1 only after placing Caddy/nginx on 127.0.0.1 in front.
TIDE_GATEWAY_PREAUTH_IP_RPS=200
TIDE_GATEWAY_PREAUTH_IP_BURST=400
TIDE_GATEWAY_TRUST_PROXY_HEADERS=0
TIDE_GATEWAY_TRUSTED_PROXIES=127.0.0.1,::1

# --- per-user rate limit ---
TIDE_GATEWAY_USER_RPS=5000
TIDE_GATEWAY_USER_BURST=10000

# --- global cost ceiling (0 = disabled) ---
# TIDE_GATEWAY_GLOBAL_COST_CAP_USD=500
# TIDE_GATEWAY_GLOBAL_COST_PERIOD=monthly

# --- bifrost, HTTP/2 & usage pipeline ---
TIDE_GATEWAY_BIFROST_POOL_SIZE=5000
# TIDE_GATEWAY_H2_MAX_CONCURRENT_STREAMS=4096
# TIDE_GATEWAY_USAGE_WORKERS=8
# TIDE_GATEWAY_USAGE_QUEUE_SIZE=65536
# TIDE_GATEWAY_PROVIDER_MAX_CONNS_PER_HOST=32768

# --- pprof (off by default; turn on briefly for PGO captures) ---
# TIDE_GATEWAY_PPROF=1

# --- CORS allowed origins ---
TIDE_GATEWAY_CORS_ALLOW_ORIGINS=http://localhost:5173,http://localhost:3000,http://localhost:8080,http://localhost:8081,http://localhost:8082,http://127.0.0.1:5173,http://127.0.0.1:8080,http://127.0.0.1:8081,http://127.0.0.1:8082

# --- log level ---
TIDE_GATEWAY_LOG_LEVEL=info
EOF
    )
    chmod 0640 "${target}"
    chown "root:${SERVICE_USER}" "${target}"
    echo "    -> edit ${target} now, then re-run this script (or just systemctl restart)"
}

enable_service() {
    echo "==> reloading systemd + enabling service"
    systemctl daemon-reload
    systemctl enable tide-gateway >/dev/null
}

main() {
    require_root
    create_user
    create_dirs
    install_binary
    install_unit
    install_env_template
    enable_service

    echo ""
    echo "================================================================"
    echo " gateway-go installed."
    echo ""
    echo " Next:"
    echo "   1. Edit ${ETC_DIR}/gateway.env with your real DB / master_key."
    echo "   2. Start:    sudo systemctl start tide-gateway"
    echo "   3. Status:   sudo systemctl status tide-gateway"
    echo "   4. Logs:     sudo journalctl -u tide-gateway -f"
    echo "   5. Health:   curl http://127.0.0.1:8002/healthz"
    echo ""
    echo " Caddy reverse proxy entry (in /etc/caddy/Caddyfile):"
    echo "   gateway.example.com {"
    echo "       reverse_proxy 127.0.0.1:8002 {"
    echo "           header_up X-Forwarded-For {remote_host}"
    echo "       }"
    echo "   }"
    echo " Then: sudo systemctl reload caddy"
    echo "================================================================"
}

main "$@"
