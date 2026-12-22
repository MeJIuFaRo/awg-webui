#!/usr/bin/env bash
# Exercise the real publication command with no credentials or remote writes.
set -euo pipefail
unset GH_TOKEN GITHUB_TOKEN
export GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main GITHUB_REPOSITORY=example/awg-webui
GITHUB_SHA=$(git rev-parse HEAD)
GIT_DIR=$(git rev-parse --absolute-git-dir)
TAG=v0.9.3
RUNNER_TEMP=$(mktemp -d)
export GITHUB_SHA GIT_DIR TAG RUNNER_TEMP
trap 'rm -rf -- "$RUNNER_TEMP"' EXIT

# Check real inputs before exercising publication guards with isolated test data.
python3 -B scripts/release.py --compose > "$RUNNER_TEMP/compose-preview"
cmp docker-compose.yaml "$RUNNER_TEMP/compose-preview"
fixture=$RUNNER_TEMP/fixture
mkdir -p "$fixture"/{scripts,config,deploy}
cp scripts/{release.py,publish-release.sh} "$fixture/scripts/"
cp config/.env.example "$fixture/config/"
cp docker-compose.yaml "$fixture/"
cd "$fixture"

write_manifest() {
  python3 -B - "${2:-$TAG}" "$1" <<'PY'
import json
from pathlib import Path
import sys

tag, fixture = sys.argv[1:]
images = {role: "sha256:" + digit * 64
          for role, digit in zip(("web", "awg", "warp", "updater", "unbound"), "12345")}
if fixture == "missing":
    del images["unbound"]
elif fixture == "extra":
    images["edge"] = "sha256:" + "6" * 64
elif fixture == "bad-digest":
    images["unbound"] = "sha256:" + "g" * 64
Path("deploy/release.json").write_text(json.dumps({"version": tag, "images": images}))
PY
}
write_manifest valid

out=$RUNNER_TEMP/release
mkdir "$out"
python3 -B scripts/release.py --compose > "$out/docker-compose.yaml"
cmp "$RUNNER_TEMP/compose-preview" "$out/docker-compose.yaml"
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
for invalid in missing extra bad-digest; do
  write_manifest "$invalid"
  if bash "$publish"; then exit 1; fi
  test ! -e "$call"
done
write_manifest missing v0.9.2
[[ "$(python3 -B scripts/release.py)" == tag=v0.9.2 ]]
if TAG=v0.9.2 bash "$publish"; then exit 1; fi
test ! -e "$call"
write_manifest valid
# Recomputing checksums must not allow replacing latest with a versioned image.
sed "s|mejiufaro/awg-webui-unbound:latest|mejiufaro/awg-webui-unbound:$TAG|" docker-compose.yaml > "$out/docker-compose.yaml"
(cd "$out" && sha256sum docker-compose.yaml env.example "sources-$TAG.tar.gz" > SHA256SUMS)
if bash "$publish"; then exit 1; fi
test ! -e "$call"
echo "Release command and publication guards verified"
