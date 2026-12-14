#!/bin/sh
# Optional Linux helper to select a random port just like the mobile wizard.
set -eu
umask 077
set -C
template=config/.env.example
[ ! -e .env ] && [ ! -L .env ] || { echo ".env already exists" >&2; exit 1; }
[ -f "$template" ] || { echo "Missing $template" >&2; exit 1; }
command -v ss >/dev/null
for i in $(seq 1 32); do
  n=$(od -An -N 2 -tu2 /dev/urandom)
  port=$((30000 + n % 20000))
  if [ -z "$(ss -H -lun "sport = :$port")" ]; then
    sed "s/^AWG_PORT=.*/AWG_PORT=$port/" "$template" >.env
    echo "AWG_PORT=$port"
    exit 0
  fi
done
exit 1
