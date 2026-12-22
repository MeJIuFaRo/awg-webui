#!/usr/bin/env bash
# The only release step with access to GH_TOKEN. Run after checks on main.
set -euo pipefail

[[ "$GITHUB_EVENT_NAME" == push && "$GITHUB_REF" == refs/heads/main ]]
[[ "$TAG" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
[[ "$GITHUB_SHA" == "$(git rev-parse HEAD)" ]]
repo=$GITHUB_REPOSITORY
out=$RUNNER_TEMP/release
[[ "$(python3 -B scripts/release.py --validate-release)" == "tag=$TAG" ]]
python3 -B scripts/release.py --compose | cmp - "$out/docker-compose.yaml"
cmp config/.env.example "$out/env.example"
(cd "$out" && sha256sum --check SHA256SUMS)

# Never reuse a tag on another commit, even if a run was retried later.
ref=$(gh api "repos/$repo/git/matching-refs/tags/$TAG" \
  --jq ".[] | select(.ref == \"refs/tags/$TAG\") | .object.sha")
if [[ -n "$ref" ]]; then
  # Resolve annotated tags to their commit as well.
  ref=$(gh api "repos/$repo/commits/tags/$TAG" --jq .sha)
fi
if [[ -n "$ref" && "$ref" != "$GITHUB_SHA" ]]; then
  echo "Tag $TAG already points to another revision" >&2
  exit 1
fi
existing=$(gh api --paginate "repos/$repo/releases?per_page=100" \
  --jq ".[] | select(.tag_name == \"$TAG\") | if .draft then \"draft\" else \"published\" end")
if [[ "$existing" == published && "$ref" == "$GITHUB_SHA" ]]; then
  echo "$TAG is already published at $GITHUB_SHA"
  exit 0
fi
if [[ -n "$existing" ]]; then
  echo "Conflicting release or draft for $TAG. Review it before retrying." >&2
  exit 1
fi

# An older run can finish after a newer version has already gone live.
latest=$(gh api "repos/$repo/releases/latest" --jq .tag_name)
mark=false
if [[ "$(printf '%s\n' "$latest" "$TAG" | sort -V | tail -1)" == "$TAG" ]]; then
  mark=true
fi
gh release create "$TAG" --repo "$repo" --target "$GITHUB_SHA" \
  --latest="$mark" --title "AWG WebUI $TAG" --notes-file "$out/NOTES.md" \
  "$out/docker-compose.yaml" "$out/env.example" "$out/sources-$TAG.tar.gz" "$out/SHA256SUMS"
