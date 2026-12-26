#!/usr/bin/env bash
# Build and deploy to the server from your Mac.
#
#   deploy/deploy.sh ubuntu@<server-ip> [domain]
#
# The domain is only needed the first time. API keys are copied from your
# local .env (never passed on the command line).
set -euo pipefail

HOST="${1:-}"
DOMAIN="${2:-}"
if [[ -z "$HOST" ]]; then
  echo "usage: deploy/deploy.sh ubuntu@<server-ip> [domain]" >&2
  exit 1
fi
if [[ -n "$DOMAIN" && ! "$DOMAIN" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]]; then
  echo "Invalid domain: $DOMAIN" >&2
  exit 1
fi

cd "$(dirname "$0")/.."
export PATH="/opt/homebrew/bin:$PATH"

echo "==> Checking server architecture"
case "$(ssh "$HOST" uname -m)" in
  aarch64 | arm64) GOARCH=arm64 ;;
  x86_64) GOARCH=amd64 ;;
  *) echo "Unsupported server architecture" >&2; exit 1 ;;
esac

echo "==> Running tests"
go test ./... >/dev/null

echo "==> Building frontend"
(cd web && npm ci --no-audit --no-fund >/dev/null && npm run build >/dev/null)

echo "==> Building server for linux/$GOARCH"
RELEASE="$(mktemp -d)"
trap 'rm -rf "$RELEASE"' EXIT
CGO_ENABLED=0 GOOS=linux GOARCH=$GOARCH go build -trimpath -ldflags "-s -w" -o "$RELEASE/stock-alerts" ./cmd/server
cp -r web/dist "$RELEASE/web"
mkdir -p "$RELEASE/deploy"
cp deploy/server-install.sh deploy/stock-alerts.service deploy/stock-alerts-backup.service deploy/stock-alerts-backup.timer deploy/Caddyfile "$RELEASE/deploy/"

REMOTE_DIR="/tmp/stock-alerts-release"
echo "==> Uploading"
ssh "$HOST" "rm -rf $REMOTE_DIR && mkdir -p $REMOTE_DIR && chmod 700 $REMOTE_DIR"
tar -C "$RELEASE" -czf - . | ssh "$HOST" "tar -C $REMOTE_DIR -xzf -"

if [[ -f .env ]]; then
  echo "==> Copying API keys from .env"
  grep -E '^(UPSTOX_ANALYTICS_TOKEN|FINNHUB_API_KEY|TELEGRAM_BOT_TOKEN|VAPID_CONTACT)=.+' .env |
    ssh "$HOST" "umask 077 && cat > $REMOTE_DIR/keys.env" || true
fi

echo "==> Installing on server"
ssh -t "$HOST" "sudo bash $REMOTE_DIR/deploy/server-install.sh $DOMAIN; rm -rf $REMOTE_DIR"
