#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
if [ ! -f .env ]; then
  umask 077
  {
    echo "TIDE_GATEWAY_ADMIN_KEY=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    echo "TIDE_GATEWAY_MASTER_KEY=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  } > .env
  {
    echo "BRAND_NAME=${BRAND_NAME:-TideRT}"
    echo "BRAND_TAGLINE=${BRAND_TAGLINE:-Gateway}"
    echo "BRAND_LOGO_URL=${BRAND_LOGO_URL:-}"
    echo "BRAND_FAVICON_URL=${BRAND_FAVICON_URL:-}"
    echo "BRAND_ACCENT=${BRAND_ACCENT:-}"
  } >> .env
  echo "Created $(pwd)/.env with this installation's keys and brand. Keep it; edit BRAND_* there to rebrand."
fi
if [ -z "${TIDE_BUILD:-}" ] && docker compose --env-file .env pull --quiet 2>/dev/null; then
  docker compose --env-file .env up -d "$@"
else
  echo "Building the images from this checkout (set TIDE_BUILD=1 to always build)."
  docker compose --env-file .env up -d --build "$@"
fi
cat <<MSG

TideRT is starting on this machine only:
  runtime    http://127.0.0.1:8000
  gateway    http://127.0.0.1:8002
  dashboard  http://127.0.0.1:8080   sign in with TIDE_GATEWAY_ADMIN_KEY from $(pwd)/.env

In the dashboard, add a provider and its key under Providers and Credentials,
then a model under Models; the runtime's agents reach it through the gateway.
Stop with: docker compose down   (data stays in Docker volumes)
MSG
