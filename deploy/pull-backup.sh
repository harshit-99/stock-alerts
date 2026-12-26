#!/usr/bin/env bash
# Copy the newest server backup to ./backups on your Mac.
#
#   deploy/pull-backup.sh ubuntu@<server-ip>
set -euo pipefail
HOST="${1:?usage: deploy/pull-backup.sh ubuntu@<server-ip>}"
cd "$(dirname "$0")/.."
LATEST="$(ssh "$HOST" "sudo ls -1t /var/lib/stock-alerts/backups/ 2>/dev/null | head -1")"
if [[ -z "$LATEST" ]]; then
  echo "No backups on the server yet (the first runs at 04:00 IST)." >&2
  exit 1
fi
mkdir -p backups
chmod 700 backups
ssh "$HOST" "sudo cat /var/lib/stock-alerts/backups/$LATEST" > "backups/$LATEST"
chmod 600 "backups/$LATEST"
echo "Saved backups/$LATEST"
