#!/usr/bin/env bash
set -euo pipefail

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
cd "$ROOT"

if [[ $# -lt 2 ]]; then
  echo "Usage: $0 <tag> <os/arch>..." >&2
  exit 2
fi
TAG="$1"
shift

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "$WORK_DIR"' EXIT

require_clean_stamp() {
  local bin="$1"
  local target="$2"
  local stamp
  stamp="$(go version -m "$bin")"
  if ! awk -F '\t' -v tag="$TAG" '
    $2 == "mod" && $4 == tag { version = 1 }
    $2 == "build" && $3 == "vcs.modified=false" { clean = 1 }
    END { exit !(version && clean) }' <<<"$stamp"; then
    echo "ERROR: $target is not stamped as a clean build of $TAG:" >&2
    echo "$stamp" >&2
    git status --short >&2
    return 1
  fi
}

write_checksums() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$@" >SHA256SUMS
  else
    shasum -a 256 "$@" >SHA256SUMS
  fi
}

mkdir "$WORK_DIR/out"
for target in "$@"; do
  os="${target%/*}"
  arch="${target#*/}"
  stage="$WORK_DIR/stage-${os}-${arch}"
  mkdir "$stage"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags="-s -w" -o "$stage/parangsae" ./cmd/parangsae
  require_clean_stamp "$stage/parangsae" "$target"
  cp README.md LICENSE "$stage/"
  mkdir -p "$stage/spec/markets"
  cp spec/markets/*.json "$stage/spec/markets/"
  tar -czf "$WORK_DIR/out/parangsae_${TAG}_${os}_${arch}.tar.gz" -C "$stage" .
done
(cd "$WORK_DIR/out" && write_checksums parangsae_*.tar.gz)
mkdir -p dist
mv "$WORK_DIR/out"/* dist/
