#!/usr/bin/env bash
# Exercise the real publication command with no credentials or remote writes.
set -euo pipefail
unset GH_TOKEN GITHUB_TOKEN
export GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_REPOSITORY=example/awg-webui
GITHUB_SHA=$(git rev-parse HEAD)
TAG=$(python3 -B scripts/release.py)
TAG=${TAG#tag=}
RUNNER_TEMP=$(mktemp -d)
export GITHUB_SHA TAG RUNNER_TEMP
trap 'rm -rf -- "$RUNNER_TEMP"' EXIT
out=$RUNNER_TEMP/release
mkdir "$out"
python3 -B scripts/release.py --compose > "$out/docker-compose.yaml"
cmp docker-compose.yaml "$out/docker-compose.yaml"
cp config/.env.example "$out/env.example"
printf 'sample' >"$out/sources-$TAG.tar.gz"
printf 'release notes' >"$out/NOTES.md"
(cd "$out" && sha256sum docker-compose.yaml env.example "sources-$TAG.tar.gz" > SHA256SUMS)
cat > "$RUNNER_TEMP/gh" <<'STUB'
#!/usr/bin/env bash
set -eu
case "$*" in
  *git/matching-refs*|*commits/tags/*) echo "${TEST_REF:-}" ;;
  *releases\?per_page*) echo "${TEST_RELEASE:-}" ;;
  *releases/latest*) echo "${TEST_LATEST:-v0.0.0}" ;;
  "release create "*) printf '%s\n' "$@" > "$RUNNER_TEMP/call" ;;
  *) exit 2 ;;
esac
STUB
chmod +x "$RUNNER_TEMP/gh"
export PATH="$RUNNER_TEMP:$PATH"
[[ "$(command -v gh)" == "$RUNNER_TEMP/gh" ]]
publish=scripts/publish-release.sh
call=$RUNNER_TEMP/call
bash "$publish"
grep -Fxq -- "$TAG" "$call"
grep -Fxq -- "--latest=true" "$call"
grep -Fxq "$GITHUB_SHA" "$call"
for file in docker-compose.yaml env.example "sources-$TAG.tar.gz" SHA256SUMS; do
  grep -Fxq "$out/$file" "$call"
done
TEST_LATEST=v9999.0.0 bash "$publish"
grep -Fxq -- "--latest=false" "$call"
rm "$call"
TEST_REF=$GITHUB_SHA TEST_RELEASE=published bash "$publish"
if TEST_REF=wrong bash "$publish"; then exit 1; fi
if TEST_RELEASE=draft bash "$publish"; then exit 1; fi
if GITHUB_EVENT_NAME=pull_request bash "$publish"; then exit 1; fi
if GITHUB_REF=refs/heads/feature bash "$publish"; then exit 1; fi
# Recomputing checksums must not allow replacing latest with a versioned image.
sed "s|mejiufaro/awg-webui:latest|mejiufaro/awg-webui:$TAG|" docker-compose.yaml > "$out/docker-compose.yaml"
(cd "$out" && sha256sum docker-compose.yaml env.example "sources-$TAG.tar.gz" > SHA256SUMS)
if bash "$publish"; then exit 1; fi
test ! -e "$call"
echo "Release command and publication guards verified"
