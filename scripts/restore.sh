#!/bin/sh
# Only use your own trusted backup on a clean host.
set -eu
[ "$#" = 1 ] || { echo "usage: sh scripts/restore.sh /safe/backup.tar.gz" >&2; exit 2; }
[ -f docker-compose.yaml ] && [ ! -e .env ] || { echo "Use a fresh Compose directory without .env" >&2; exit 1; }
umask 077
volumes="identity state auth dnsdata certificates proxy"
contents=$(tar tzf "$1")
for v in traffic wgcf-state masque-state masque-account events; do
  if echo "$contents" | grep -Fqx "$v/"; then
    volumes="$volumes $v"
  fi
done
for v in $volumes; do
  if docker volume inspect "awg-webui_$v" >/dev/null 2>&1; then
    echo "Existing volume awg-webui_$v. Refusing to overwrite." >&2; exit 1
  fi
done
for file in .env identity/defaults.json state/peers.db auth/admin.json dnsdata/config.json; do
  echo "$contents" | grep -Fx "$file" >/dev/null || { echo "Missing $file" >&2; exit 1; }
done
archive=$1
image=alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2
set -- --network none --read-only --tmpfs /snapshot
for v in $volumes; do
  docker volume create --label com.docker.compose.project=awg-webui --label "com.docker.compose.volume=$v" "awg-webui_$v" >/dev/null
  set -- "$@" --mount "type=volume,source=awg-webui_$v,destination=/snapshot/$v"
done
docker run --rm -i "$@" "$image" sh -ec 'cd /snapshot; tar xzf -; cat .env' <"$archive" >.env
echo "Restored. Check .env and run docker compose up -d."
