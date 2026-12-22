#!/usr/bin/env bash
set -euo pipefail

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
cd "$ROOT"

TLC_VERSION="v1.7.4"
TLC_JAR="$ROOT/specs/tla/tla2tools.jar"
TLC_URL="https://github.com/tlaplus/tlaplus/releases/download/${TLC_VERSION}/tla2tools.jar"
TLC_SHA256="936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88"
MAX_GO_BYTES=32768
MAX_FILE_BYTES=512000

verify_sha256() {
  local expected="$1"
  local file="$2"
  if command -v sha256sum >/dev/null 2>&1; then
    echo "${expected}  ${file}" | sha256sum -c -
  else
    echo "${expected}  ${file}" | shasum -a 256 -c -
  fi
}

cmd_fetch_tlc() {
  if [[ -f "$TLC_JAR" ]]; then
    if verify_sha256 "$TLC_SHA256" "$TLC_JAR" >/dev/null 2>&1; then
      return 0
    fi
    rm -f "$TLC_JAR"
  fi
  mkdir -p "$(dirname "$TLC_JAR")"
  curl -fsSL -o "$TLC_JAR" -L "$TLC_URL"
  verify_sha256 "$TLC_SHA256" "$TLC_JAR"
}

cmd_fmt() {
  local unformatted
  unformatted="$(gofmt -l .)"
  if [[ -n "$unformatted" ]]; then
    echo "Unformatted Go files:" >&2
    echo "$unformatted" >&2
    return 1
  fi
}

cmd_filesize() {
  local fail=0
  local f size
  while IFS= read -r f; do
    [[ -f "$f" ]] || continue
    case "$f" in
      internal/ingest/opendart/cp949_table.go|*_test.go) continue ;;
    esac
    size=$(wc -c < "$f" | tr -d ' ')
    if [[ "$size" -gt "$MAX_GO_BYTES" ]]; then
      echo "ERROR: $f is ${size} bytes (max ${MAX_GO_BYTES} bytes for production .go files). Split into cohesive files." >&2
      fail=1
    fi
  done < <(git ls-files '*.go'; git ls-files --others --exclude-standard '*.go')

  while IFS= read -r f; do
    [[ -f "$f" ]] || continue
    case "$f" in
      *.go|data/*|specs/tla/tla2tools.jar|research/*) continue ;;
    esac
    size=$(wc -c < "$f" | tr -d ' ')
    if [[ "$size" -gt "$MAX_FILE_BYTES" ]]; then
      echo "ERROR: $f is ${size} bytes (max ${MAX_FILE_BYTES} bytes). Do not commit oversized files." >&2
      fail=1
    fi
  done < <(git ls-files; git ls-files --others --exclude-standard)

  return "$fail"
}

cmd_lint() {
  if ! command -v golangci-lint >/dev/null 2>&1; then
    echo "ERROR: golangci-lint not found in PATH. Install v2.16.0+ (e.g. brew install golangci-lint)." >&2
    return 1
  fi
  if ! command -v deadcode >/dev/null 2>&1; then
    echo "ERROR: deadcode not found in PATH. Install via: go install golang.org/x/tools/cmd/deadcode@latest" >&2
    return 1
  fi
  golangci-lint config verify
  golangci-lint run ./...
  local dead
  dead="$(deadcode -test ./...)"
  if [[ -n "$dead" ]]; then
    echo "ERROR: Unreachable dead code detected:" >&2
    echo "$dead" >&2
    return 1
  fi
}

cmd_go() {
  cmd_fmt
  go vet ./...
  cmd_filesize
  cmd_lint
  local tmp_dir
  tmp_dir="$(mktemp -d)"
  trap 'rm -rf "$tmp_dir"' RETURN
  go build -o "$tmp_dir/" ./cmd/...
  go test -count=1 -race ./...
}

cmd_tla() {
  cmd_fetch_tlc
  java -XX:+UseParallelGC -Xmx512m -cp "$TLC_JAR" tlc2.TLC \
    -workers 1 \
    -cleanup \
    -config spec/arch/ArchitecturePolicy.cfg \
    spec/arch/ArchitecturePolicy.tla
  (
    cd specs/tla
    java -XX:+UseParallelGC -Xmx512m -cp "$TLC_JAR" tlc2.TLC \
      -workers 1 \
      -cleanup \
      -config ManifestWrite.cfg \
      ManifestWrite.tla
  )
  (
    cd specs/tla/execution
    java -XX:+UseParallelGC -Xmx2g -cp "$TLC_JAR" tlc2.TLC \
      -workers 1 \
      -cleanup \
      -config OrderLifecycle.cfg \
      OrderLifecycle.tla
  )
}

cmd_heavy_fuzz() {
  go test -fuzz=FuzzMulDivMatchesBigRat -fuzztime="${FUZZTIME:-60s}" ./internal/fixed
}

cmd_heavy_tlc() {
  cmd_fetch_tlc
  (
    cd specs/tla/execution
    java -XX:+UseParallelGC -Xmx2g -cp "$TLC_JAR" tlc2.TLC \
      -workers 1 \
      -cleanup \
      -config OrderLifecycleTwoIntentSafety.cfg \
      OrderLifecycle.tla
  )
  (
    cd specs/tla/signals
    java -XX:+UseParallelGC -Xmx2g -cp "$TLC_JAR" tlc2.TLC \
      -workers 1 \
      -cleanup \
      -config SignalAggregation.cfg \
      SignalAggregation.tla
  )
}

usage() {
  echo "Usage: $0 [all|go|fmt|filesize|lint|tla|fetch-tlc|heavy-fuzz|heavy-tlc]" >&2
  exit 2
}

case "${1:-all}" in
  all)
    cmd_go
    cmd_tla
    ;;
  go)
    cmd_go
    ;;
  fmt)
    cmd_fmt
    ;;
  filesize)
    cmd_filesize
    ;;
  lint)
    cmd_lint
    ;;
  tla)
    cmd_tla
    ;;
  fetch-tlc)
    cmd_fetch_tlc
    ;;
  heavy-fuzz)
    cmd_heavy_fuzz
    ;;
  heavy-tlc)
    cmd_heavy_tlc
    ;;
  *)
    usage
    ;;
esac
