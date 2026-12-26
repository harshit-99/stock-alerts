#!/usr/bin/env bash
# Create an account on the server (prompts for the password).
#
#   deploy/adduser.sh ubuntu@<server-ip> <username>
#
# Use "passwd" as a third argument to change an existing password instead.
set -euo pipefail
HOST="${1:?usage: deploy/adduser.sh ubuntu@<server-ip> <username> [passwd]}"
USERNAME="${2:?usage: deploy/adduser.sh ubuntu@<server-ip> <username> [passwd]}"
CMD="${3:-adduser}"
if [[ ! "$USERNAME" =~ ^[A-Za-z0-9._-]{3,32}$ ]]; then
  echo "Username must be 3-32 letters, digits, dots, dashes or underscores." >&2
  exit 1
fi
if [[ "$CMD" != "adduser" && "$CMD" != "passwd" ]]; then
  echo "Third argument must be adduser or passwd." >&2
  exit 1
fi
ssh -t "$HOST" "sudo -u stockalerts env ENV_FILE=/etc/stock-alerts/env /opt/stock-alerts/stock-alerts $CMD $USERNAME"
