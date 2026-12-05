#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 1 ]]; then
  printf 'Usage: %s <output-directory>\n' "$0" >&2
  exit 2
fi

mkdir -p "$1"
output=$(cd "$1" && pwd)
cd "$(dirname "$0")/.."
if [[ ! -f LICENSE ]]; then
  printf 'A project LICENSE is required before packaging a release.\n' >&2
  exit 1
fi

bundle=$(mktemp -d)
trap 'rm -rf -- "$bundle"' EXIT
cp LICENSE THIRD_PARTY_NOTICES.md .opencode/skills/fit-run-analysis/SKILL.md "$bundle/"
cp "$(go env GOROOT)/LICENSE" "$bundle/LICENSE-Go"

archives=()
for os in linux darwin; do
  for arch in amd64 arm64; do
    archive="runfit-$os-$arch.tar.gz"
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -buildvcs=false -o "$bundle/runfit" .
    tar -czf "$output/$archive" -C "$bundle" runfit SKILL.md LICENSE LICENSE-Go THIRD_PARTY_NOTICES.md
    archives+=("$archive")
  done
done

cd "$output"
shasum -a 256 "${archives[@]}" > SHA256SUMS
