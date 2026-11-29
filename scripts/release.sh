#!/usr/bin/env bash
# Cut a release locally: checks the tree, runs the gate, builds every binary and prints the tag command.
# Usage: scripts/release.sh v0.1.0
# It never pushes or publishes: it prints the commands that do (git tag, git push, gh release create).
set -euo pipefail

version="${1:-}"
if [[ ! "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
  echo "usage: $0 vMAJOR.MINOR.PATCH (e.g. v0.1.0)" >&2
  exit 2
fi
cd "$(dirname "$0")/.."

if [[ -n "$(git status --porcelain)" ]]; then
  echo "the working tree is not clean; commit or stash first" >&2
  exit 1
fi
if git rev-parse -q --verify "refs/tags/$version" >/dev/null; then
  echo "tag $version already exists" >&2
  exit 1
fi

make review
# Build from a tag-equivalent state: VERSION is passed explicitly because the tag does not exist yet.
make release VERSION="$version"

(cd dist && (sha256sum --check sha256sums.txt 2>/dev/null || shasum -a 256 --check sha256sums.txt))
stamp="$(./dist/telltale-"$version"-"$(go env GOOS)"-"$(go env GOARCH)" version 2>/dev/null || true)"
if [[ -n "$stamp" && "$stamp" != "$version" ]]; then
  echo "version stamp is '$stamp', want '$version'" >&2
  exit 1
fi

pre=""
[[ "$version" == *-* ]] && pre=" --prerelease"
echo
echo "Built and checked dist/ for $version. To publish:"
echo "  git tag -a $version -m \"Telltale $version\""
echo "  git push origin main $version"
echo "  gh release create $version dist/telltale-$version-* dist/sha256sums.txt --title \"Telltale $version\" --notes-file CHANGELOG.md$pre"
