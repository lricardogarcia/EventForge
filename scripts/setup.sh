#!/bin/sh
# Creates .env with freshly generated secrets. Refuses to overwrite an existing
# file, because losing the master key makes stored signing secrets unreadable.
set -eu
cd "$(dirname "$0")/.."

if [ -e .env ]; then
  echo ".env already exists; leaving it untouched."
  exit 0
fi

hex() { od -An -N"$1" -tx1 /dev/urandom | tr -d ' \n'; }
key=$(head -c 32 /dev/urandom | base64 | tr -d '\n')

umask 077
# Passwords start with a letter so that nats.conf never parses one as a number.
sed -e "s|^POSTGRES_PASSWORD=.*|POSTGRES_PASSWORD=p$(hex 24)|" \
    -e "s|^NATS_PASSWORD=.*|NATS_PASSWORD=n$(hex 24)|" \
    -e "s|^EVENTFORGE_MASTER_KEYS=.*|EVENTFORGE_MASTER_KEYS=1:$key|" \
    -e "s|^GRAFANA_ADMIN_PASSWORD=.*|GRAFANA_ADMIN_PASSWORD=g$(hex 16)|" \
    .env.example > .env
echo "Created .env with random secrets. Back it up somewhere safe and never commit it."
