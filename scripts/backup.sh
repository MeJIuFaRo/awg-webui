#!/bin/sh
# Cold backup. Run from the Compose directory. The supplied path must be new.
set -eu
[ "$#" = 1 ] || { echo "usage: sh scripts/backup.sh /safe/new.tar.gz" >&2; exit 2; }
[ -f docker-compose.yaml ] && [ -f .env ] || exit 1
archive=$1
umask 077
set -C
exec 3>"$archive"
image=$(docker compose images -q web | head -n1)
[ -n "$image" ] || { echo "web container missing" >&2; exit 1; }
set -- --network none --read-only --user 0:0
for v in identity state auth dnsdata certificates proxy; do
  docker volume inspect "awg-webui_$v" >/dev/null
  set -- "$@" --mount "type=volume,source=awg-webui_$v,destination=/snapshot/$v,readonly"
done
set -- "$@" --mount "type=bind,source=$PWD/.env,destination=/snapshot/.env,readonly"
trap 'docker compose start unbound awg dns web edge >&2' EXIT
docker compose stop edge web dns awg unbound >&2
docker run --rm "$@" --entrypoint tar "$image" -C /snapshot -czf - .env identity state auth dnsdata certificates proxy >&3
exec 3>&-
tar tzf "$archive" >/dev/null
echo "Backup verified: $archive"
