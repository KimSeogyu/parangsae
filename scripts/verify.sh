#!/usr/bin/env bash
set -euo pipefail

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
cd "$ROOT"

GOLANGCI_VERSION="v2.16.0"
DEADCODE_VERSION="v0.54.0"
TLC_VERSION="v1.7.4"
TLC_URL="https://github.com/tlaplus/tlaplus/releases/download/${TLC_VERSION}/tla2tools.jar"
TLC_SHA256="936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88"

TOOLS_DIR="${PARANGSAE_TOOLS_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/parangsae-tools}"
TLC_JAR="$TOOLS_DIR/tla/tla2tools-${TLC_VERSION}.jar"

MAX_GO_BYTES=32768
MAX_FILE_BYTES=512000

detect_platform() {
  local os arch
  case "$(uname -s)" in
    Darwin) os="darwin" ;;
    Linux) os="linux" ;;
    *)
      echo "ERROR: unsupported OS $(uname -s)" >&2
      return 1
      ;;
  esac
  case "$(uname -m)" in
    arm64|aarch64) arch="arm64" ;;
    x86_64|amd64) arch="amd64" ;;
    *)
      echo "ERROR: unsupported architecture $(uname -m)" >&2
      return 1
      ;;
  esac
  echo "${os}-${arch}"
}

golangci_sha256() {
  case "$1" in
    darwin-amd64) echo "7710ab59de86192b35ec8426689c2f872a76ee4bd9bb32d1b5250a46bcdbe073" ;;
    darwin-arm64) echo "8f3104e0d219eab74e020263cc3b7a19f5b8868bbf4778ccce2eaaa86bfe5bcf" ;;
    linux-amd64)  echo "9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758" ;;
    linux-arm64)  echo "528fd13315d32c624407cbd1f8e0193cbb469c3911ff5c998fbc5a40091e1066" ;;
    *)
      echo "ERROR: no pinned golangci-lint ${GOLANGCI_VERSION} checksum for platform $1" >&2
      return 1
      ;;
  esac
}

verify_sha256() {
  local expected="$1"
  local file="$2"
  if command -v sha256sum >/dev/null 2>&1; then
    echo "${expected}  ${file}" | sha256sum -c -
  else
    echo "${expected}  ${file}" | shasum -a 256 -c -
  fi
}

tools_bin_dir() {
  local platform
  platform="$(detect_platform)"
  echo "${TOOLS_DIR}/bin/${platform}"
}

ensure_golangci_lint() {
  local platform bin_dir bin ver expected tmp archive extracted
  platform="$(detect_platform)"
  bin_dir="${TOOLS_DIR}/bin/${platform}"
  bin="${bin_dir}/golangci-lint"
  ver="${GOLANGCI_VERSION#v}"
  if [[ -x "$bin" ]] && "$bin" --version 2>/dev/null | grep -q "version ${ver} "; then
    return 0
  fi
  expected="$(golangci_sha256 "$platform")"
  mkdir -p "$bin_dir"
  tmp="$(mktemp -d "${bin_dir}/.golangci.XXXXXX")"
  archive="${tmp}/golangci-lint.tar.gz"
  if ! curl -fsSL -o "$archive" \
    "https://github.com/golangci/golangci-lint/releases/download/${GOLANGCI_VERSION}/golangci-lint-${ver}-${platform}.tar.gz" \
    || ! verify_sha256 "$expected" "$archive" >/dev/null \
    || ! tar -xzf "$archive" -C "$tmp" --strip-components=1 "golangci-lint-${ver}-${platform}/golangci-lint"; then
    rm -rf "$tmp"
    return 1
  fi
  extracted="${tmp}/golangci-lint"
  chmod 0755 "$extracted"
  mv -f "$extracted" "$bin"
  rm -rf "$tmp"
}

ensure_deadcode() {
  local platform bin_dir bin active_go built_first built_mod tmp
  platform="$(detect_platform)"
  bin_dir="${TOOLS_DIR}/bin/${platform}"
  bin="${bin_dir}/deadcode"
  active_go="$(go env GOVERSION)"
  if [[ -x "$bin" ]]; then
    built_first="$(go version -m "$bin" 2>/dev/null | head -n 1 || true)"
    built_mod="$(go version -m "$bin" 2>/dev/null | awk '$1 == "mod" && $2 == "golang.org/x/tools" { print $3 }' || true)"
    if [[ "$built_mod" == "$DEADCODE_VERSION" ]] && [[ "$built_first" == *": ${active_go}"* ]]; then
      return 0
    fi
  fi
  mkdir -p "$bin_dir"
  tmp="$(mktemp -d "${bin_dir}/.deadcode.XXXXXX")"
  if ! GOBIN="$tmp" go install "golang.org/x/tools/cmd/deadcode@${DEADCODE_VERSION}"; then
    rm -rf "$tmp"
    return 1
  fi
  chmod 0755 "${tmp}/deadcode"
  mv -f "${tmp}/deadcode" "$bin"
  rm -rf "$tmp"
}

ensure_tools() {
  local bin_dir
  bin_dir="$(tools_bin_dir)"
  ensure_golangci_lint
  ensure_deadcode
  export PATH="${bin_dir}:${PATH}"
}

ensure_git_hooks() {
  if [[ -n "${CI:-}" ]]; then
    return 0
  fi
  if [[ ! -d "$ROOT/.githooks" ]]; then
    return 0
  fi
  if ! git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    return 0
  fi
  local cur
  cur="$(git config --get core.hooksPath 2>/dev/null || true)"
  if [[ "$cur" != ".githooks" ]]; then
    git config core.hooksPath .githooks
  fi
}

cmd_fetch_tlc() {
  local dir tmp jar
  dir="$(dirname "$TLC_JAR")"
  if [[ -f "$TLC_JAR" ]]; then
    if verify_sha256 "$TLC_SHA256" "$TLC_JAR" >/dev/null 2>&1; then
      return 0
    fi
    rm -f "$TLC_JAR"
  fi
  mkdir -p "$dir"
  tmp="$(mktemp -d "${dir}/.tlc.XXXXXX")"
  jar="${tmp}/tla2tools.jar"
  if ! curl -fsSL -o "$jar" -L "$TLC_URL" || ! verify_sha256 "$TLC_SHA256" "$jar" >/dev/null; then
    rm -rf "$tmp"
    return 1
  fi
  mv -f "$jar" "$TLC_JAR"
  rm -rf "$tmp"
}

cmd_setup() {
  ensure_tools
  ensure_git_hooks
}

cmd_ensure_tools() {
  ensure_tools
  tools_bin_dir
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

check_file_size() {
  local f="$1"
  local size
  [[ -f "$f" ]] || return 0
  case "$f" in
    internal/ingest/opendart/cp949_table.go|*_test.go)
      return 0
      ;;
    *.go)
      size=$(wc -c < "$f" | tr -d ' ')
      if [[ "$size" -gt "$MAX_GO_BYTES" ]]; then
        echo "ERROR: $f is ${size} bytes (max ${MAX_GO_BYTES} bytes for production .go files). Split into cohesive files." >&2
        return 1
      fi
      ;;
    data/*|specs/tla/tla2tools.jar|research/*)
      return 0
      ;;
    *)
      size=$(wc -c < "$f" | tr -d ' ')
      if [[ "$size" -gt "$MAX_FILE_BYTES" ]]; then
        echo "ERROR: $f is ${size} bytes (max ${MAX_FILE_BYTES} bytes). Do not commit oversized files." >&2
        return 1
      fi
      ;;
  esac
}

cmd_filesize() {
  local fail=0
  local f
  while IFS= read -r f; do
    check_file_size "$f" || fail=1
  done < <(git ls-files; git ls-files --others --exclude-standard)
  return "$fail"
}

cmd_lint() {
  ensure_tools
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

cmd_pre_commit() {
  local fail=0
  local verify_cfg=0
  local f
  local staged=()
  local go_files=()
  local pkgs=()

  while IFS= read -r f; do
    [[ -n "$f" ]] || continue
    staged+=("$f")
    check_file_size "$f" || fail=1
    case "$f" in
      .golangci.yml|.golangci.yaml) verify_cfg=1 ;;
    esac
    if [[ "$f" == *.go ]]; then
      go_files+=("$f")
    fi
  done < <(git diff --cached --name-only --diff-filter=ACMR)

  if [[ "$fail" -ne 0 ]]; then
    return 1
  fi
  if [[ "${#staged[@]}" -eq 0 ]]; then
    return 0
  fi

  local go_count=0
  go_count="${#go_files[@]}"
  if [[ "$go_count" -gt 0 ]]; then
    if git diff --cached -U0 -- '*.go' | grep -qE '^\+.*//\s*nolint'; then
      echo "ERROR: Adding //nolint suppressions is forbidden. Fix the root cause instead." >&2
      return 1
    fi
  fi

  if [[ "$verify_cfg" -eq 0 && "$go_count" -eq 0 ]]; then
    return 0
  fi

  ensure_tools

  if [[ "$verify_cfg" -eq 1 ]]; then
    golangci-lint config verify
  fi

  if [[ "$go_count" -eq 0 ]]; then
    return 0
  fi

  local unformatted
  for f in "${go_files[@]+"${go_files[@]}"}"; do
    [[ -f "$f" ]] || continue
    if git diff --quiet -- "$f"; then
      golangci-lint fmt "$f"
      git add "$f"
    else
      unformatted="$(gofmt -l "$f")"
      if [[ -n "$unformatted" ]]; then
        echo "ERROR: $f has unstaged changes and is unformatted. Run gofmt -w $f and re-stage." >&2
        return 1
      fi
    fi
  done

  while IFS= read -r f; do
    [[ -n "$f" ]] && pkgs+=("$f")
  done < <(
    for f in "${go_files[@]+"${go_files[@]}"}"; do
      [[ -f "$f" ]] && dirname "$f"
    done | sort -u | sed 's|^|./|'
  )

  if [[ "${#pkgs[@]}" -gt 0 ]]; then
    golangci-lint run \
      --output.text.path=stdout \
      --output.text.colors=false \
      --output.text.print-issued-lines=false \
      --output.text.print-linter-name=true \
      --show-stats=false \
      "${pkgs[@]}"
  fi
}

cmd_go() {
  ensure_git_hooks
  cmd_fmt
  go vet ./...
  cmd_filesize
  cmd_lint
  local tmp_dir
  tmp_dir="$(mktemp -d)"
  if ! go build -o "$tmp_dir/" ./cmd/...; then
    rm -rf "$tmp_dir"
    return 1
  fi
  rm -rf "$tmp_dir"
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
  echo "Usage: $0 [all|go|fmt|filesize|lint|pre-commit|setup|ensure-tools|tla|fetch-tlc|heavy-fuzz|heavy-tlc]" >&2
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
  pre-commit)
    cmd_pre_commit
    ;;
  setup)
    cmd_setup
    ;;
  ensure-tools)
    cmd_ensure_tools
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
