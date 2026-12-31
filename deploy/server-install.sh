#!/usr/bin/env bash
# Runs on the server as root. Safe to run repeatedly: the first run sets the
# server up, later runs just install the new release and restart.
#
#   sudo bash server-install.sh <domain>
set -euo pipefail

RELEASE_DIR="$(cd "$(dirname "$0")/.." && pwd)"
APP_DIR=/opt/stock-alerts
DATA_DIR=/var/lib/stock-alerts
CONF_DIR=/etc/stock-alerts
ENV_FILE=$CONF_DIR/env

if [[ $EUID -ne 0 ]]; then
  echo "Run with sudo." >&2
  exit 1
fi

DOMAIN="${1:-}"
if [[ -z "$DOMAIN" && -f $CONF_DIR/domain ]]; then
  DOMAIN="$(cat $CONF_DIR/domain)"
fi
if [[ -z "$DOMAIN" ]]; then
  echo "First run needs the domain, e.g. sudo bash server-install.sh myalerts.duckdns.org" >&2
  exit 1
fi
if [[ ! "$DOMAIN" =~ ^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$ ]]; then
  echo "Invalid domain: $DOMAIN" >&2
  exit 1
fi

echo "==> Packages"
if ! command -v caddy >/dev/null; then
  apt-get update -q
  DEBIAN_FRONTEND=noninteractive apt-get install -y -q caddy
fi

echo "==> Firewall (ports 80 and 443)"
# Oracle's Ubuntu images block everything except SSH in iptables, separately
# from the cloud security list.
if command -v iptables >/dev/null && ! iptables -C INPUT -p tcp -m multiport --dports 80,443 -m conntrack --ctstate NEW -j ACCEPT 2>/dev/null; then
  iptables -I INPUT 1 -p tcp -m multiport --dports 80,443 -m conntrack --ctstate NEW -j ACCEPT
  if command -v netfilter-persistent >/dev/null; then
    netfilter-persistent save
  fi
fi

echo "==> Service user and folders"
id stockalerts >/dev/null 2>&1 || useradd --system --home-dir $DATA_DIR --shell /usr/sbin/nologin stockalerts
install -d -o stockalerts -g stockalerts -m 0700 $DATA_DIR
install -d -o root -g root -m 0755 $APP_DIR
install -d -o root -g stockalerts -m 0750 $CONF_DIR
echo "$DOMAIN" > $CONF_DIR/domain

if [[ ! -f $ENV_FILE ]]; then
  cat > $ENV_FILE <<EOF
LISTEN_ADDR=127.0.0.1:8080
DB_PATH=$DATA_DIR/stock-alerts.db
WEB_DIR=$APP_DIR/web
FEED_MODE=live
COOKIE_SECURE=true
TRUST_PROXY=true
UPSTOX_ANALYTICS_TOKEN=
FINNHUB_API_KEY=
TELEGRAM_BOT_TOKEN=
VAPID_CONTACT=
EOF
fi
chown root:stockalerts $ENV_FILE
chmod 0640 $ENV_FILE

# deploy.sh copies API keys from your local .env into keys.env (mode 0600) in
# the release folder; they are merged into the server env file, then deleted.
if [[ -f "$RELEASE_DIR/keys.env" ]]; then
  while IFS='=' read -r key value; do
    case "$key" in
      UPSTOX_ANALYTICS_TOKEN|FINNHUB_API_KEY|TELEGRAM_BOT_TOKEN|VAPID_CONTACT)
        grep -v "^$key=" $ENV_FILE > $ENV_FILE.tmp || true
        printf '%s=%s\n' "$key" "$value" >> $ENV_FILE.tmp
        mv $ENV_FILE.tmp $ENV_FILE
        ;;
    esac
  done < "$RELEASE_DIR/keys.env"
  shred -u "$RELEASE_DIR/keys.env" 2>/dev/null || rm -f "$RELEASE_DIR/keys.env"
  chown root:stockalerts $ENV_FILE
  chmod 0640 $ENV_FILE
fi

echo "==> Installing release"
install -m 0755 "$RELEASE_DIR/stock-alerts" $APP_DIR/stock-alerts.new
mv $APP_DIR/stock-alerts.new $APP_DIR/stock-alerts
rm -rf $APP_DIR/web.new
cp -r "$RELEASE_DIR/web" $APP_DIR/web.new
rm -rf $APP_DIR/web
mv $APP_DIR/web.new $APP_DIR/web

install -m 0644 "$RELEASE_DIR/deploy/stock-alerts.service" /etc/systemd/system/stock-alerts.service
install -m 0644 "$RELEASE_DIR/deploy/stock-alerts-backup.service" /etc/systemd/system/stock-alerts-backup.service
install -m 0644 "$RELEASE_DIR/deploy/stock-alerts-backup.timer" /etc/systemd/system/stock-alerts-backup.timer

sed "s/{DOMAIN}/$DOMAIN/" "$RELEASE_DIR/deploy/Caddyfile" > /etc/caddy/Caddyfile
caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null

systemctl daemon-reload
systemctl enable --now stock-alerts-backup.timer >/dev/null
systemctl enable stock-alerts >/dev/null
systemctl restart stock-alerts
systemctl reload caddy || systemctl restart caddy

# Startup takes a few seconds on the small free servers, so poll instead of
# checking once.
for _ in $(seq 1 30); do
  if curl -fsS http://127.0.0.1:8080/healthz >/dev/null 2>&1; then
    echo "==> Running at https://$DOMAIN"
    exit 0
  fi
  sleep 1
done
echo "Service did not start within 30 seconds. Recent logs:" >&2
journalctl -u stock-alerts -n 30 --no-pager >&2
exit 1
