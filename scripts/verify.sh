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
LOCK_TIMEOUT_SEC=180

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

dir_mtime_epoch() {
  local d="$1"
  if stat -f %m "$d" >/dev/null 2>&1; then
    stat -f %m "$d"
  else
    stat -c %Y "$d"
  fi
}

acquire_lock() {
  local lock_dir="$1"
  local deadline now mtime
  mkdir -p "$(dirname "$lock_dir")"
  deadline=$(( $(date +%s) + LOCK_TIMEOUT_SEC ))
  while ! mkdir "$lock_dir" 2>/dev/null; do
    now=$(date +%s)
    if [[ -d "$lock_dir" ]]; then
      mtime="$(dir_mtime_epoch "$lock_dir" 2>/dev/null || echo "$now")"
      if [[ $(( now - mtime )) -gt "$LOCK_TIMEOUT_SEC" ]]; then
        rm -rf "$lock_dir"
        continue
      fi
    fi
    if [[ "$now" -ge "$deadline" ]]; then
      echo "ERROR: timed out waiting for tool cache lock $lock_dir" >&2
      return 1
    fi
    sleep 0.1
  done
}

release_lock() {
  rm -rf "$1"
}

golangci_bin_path() {
  local platform
  platform="$(detect_platform)"
  echo "${TOOLS_DIR}/golangci-lint/${GOLANGCI_VERSION}/${platform}/golangci-lint"
}

deadcode_bin_path() {
  local platform active_go
  platform="$(detect_platform)"
  active_go="$(go env GOVERSION)"
  echo "${TOOLS_DIR}/deadcode/${DEADCODE_VERSION}/${active_go}/${platform}/deadcode"
}

ensure_golangci_lint() {
  local platform bin bin_dir lock_dir ver expected tmp archive extracted
  platform="$(detect_platform)"
  bin="${TOOLS_DIR}/golangci-lint/${GOLANGCI_VERSION}/${platform}/golangci-lint"
  if [[ -x "$bin" ]]; then
    return 0
  fi
  bin_dir="$(dirname "$bin")"
  lock_dir="${bin_dir}.lock"
  acquire_lock "$lock_dir"
  if [[ -x "$bin" ]]; then
    release_lock "$lock_dir"
    return 0
  fi
  ver="${GOLANGCI_VERSION#v}"
  if ! expected="$(golangci_sha256 "$platform")"; then
    release_lock "$lock_dir"
    return 1
  fi
  mkdir -p "$bin_dir"
  tmp="$(mktemp -d "${bin_dir}/.golangci.XXXXXX")"
  archive="${tmp}/golangci-lint.tar.gz"
  if ! curl -fsSL -o "$archive" \
    "https://github.com/golangci/golangci-lint/releases/download/${GOLANGCI_VERSION}/golangci-lint-${ver}-${platform}.tar.gz" \
    || ! verify_sha256 "$expected" "$archive" >/dev/null \
    || ! tar -xzf "$archive" -C "$tmp" --strip-components=1 "golangci-lint-${ver}-${platform}/golangci-lint"; then
    rm -rf "$tmp"
    release_lock "$lock_dir"
    return 1
  fi
  extracted="${tmp}/golangci-lint"
  chmod 0755 "$extracted"
  mv -f "$extracted" "$bin"
  rm -rf "$tmp"
  release_lock "$lock_dir"
}

ensure_deadcode() {
  local bin bin_dir lock_dir tmp
  bin="$(deadcode_bin_path)"
  if [[ -x "$bin" ]]; then
    return 0
  fi
  bin_dir="$(dirname "$bin")"
  lock_dir="${bin_dir}.lock"
  acquire_lock "$lock_dir"
  if [[ -x "$bin" ]]; then
    release_lock "$lock_dir"
    return 0
  fi
  mkdir -p "$bin_dir"
  tmp="$(mktemp -d "${bin_dir}/.deadcode.XXXXXX")"
  if ! GOBIN="$tmp" go install "golang.org/x/tools/cmd/deadcode@${DEADCODE_VERSION}"; then
    rm -rf "$tmp"
    release_lock "$lock_dir"
    return 1
  fi
  chmod 0755 "${tmp}/deadcode"
  mv -f "${tmp}/deadcode" "$bin"
  rm -rf "$tmp"
  release_lock "$lock_dir"
}

ensure_tools() {
  local gl_bin dc_bin
  ensure_golangci_lint
  ensure_deadcode
  gl_bin="$(golangci_bin_path)"
  dc_bin="$(deadcode_bin_path)"
  export PATH="$(dirname "$gl_bin"):$(dirname "$dc_bin"):${PATH}"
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
  local dir lock_dir tmp jar
  dir="$(dirname "$TLC_JAR")"
  if [[ -f "$TLC_JAR" ]]; then
    if verify_sha256 "$TLC_SHA256" "$TLC_JAR" >/dev/null 2>&1; then
      return 0
    fi
  fi
  lock_dir="${dir}/tla2tools-${TLC_VERSION}.lock"
  acquire_lock "$lock_dir"
  if [[ -f "$TLC_JAR" ]]; then
    if verify_sha256 "$TLC_SHA256" "$TLC_JAR" >/dev/null 2>&1; then
      release_lock "$lock_dir"
      return 0
    fi
    rm -f "$TLC_JAR"
  fi
  mkdir -p "$dir"
  tmp="$(mktemp -d "${dir}/.tlc.XXXXXX")"
  jar="${tmp}/tla2tools.jar"
  if ! curl -fsSL -o "$jar" -L "$TLC_URL" || ! verify_sha256 "$TLC_SHA256" "$jar" >/dev/null; then
    rm -rf "$tmp"
    release_lock "$lock_dir"
    return 1
  fi
  mv -f "$jar" "$TLC_JAR"
  rm -rf "$tmp"
  release_lock "$lock_dir"
}

cmd_setup() {
  ensure_tools
  ensure_git_hooks
}

cmd_ensure_tools() {
  ensure_tools
  dirname "$(golangci_bin_path)"
}

cmd_ensure_golangci_lint() {
  ensure_golangci_lint
  golangci_bin_path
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
  if [[ "$verify_cfg" -eq 0 && "$go_count" -eq 0 ]]; then
    return 0
  fi

  if [[ "$go_count" -gt 0 ]]; then
    python3 "$ROOT/scripts/check_go_comments.py" "${go_files[@]+"${go_files[@]}"}"
  fi

  ensure_golangci_lint
  local gl_bin
  gl_bin="$(golangci_bin_path)"

  if [[ "$verify_cfg" -eq 1 ]]; then
    "$gl_bin" config verify
  fi

  if [[ "$go_count" -eq 0 ]]; then
    return 0
  fi

  local unformatted
  for f in "${go_files[@]+"${go_files[@]}"}"; do
    [[ -f "$f" ]] || continue
    if git diff --quiet -- "$f"; then
      "$gl_bin" fmt "$f"
      check_file_size "$f" || fail=1
      git add "$f"
    else
      unformatted="$(gofmt -l "$f")"
      if [[ -n "$unformatted" ]]; then
        echo "ERROR: $f has unstaged changes and is unformatted. Run gofmt -w $f and re-stage." >&2
        return 1
      fi
    fi
  done

  if [[ "$fail" -ne 0 ]]; then
    return 1
  fi

  while IFS= read -r f; do
    [[ -n "$f" ]] && pkgs+=("$f")
  done < <(
    for f in "${go_files[@]+"${go_files[@]}"}"; do
      [[ -f "$f" ]] && dirname "$f"
    done | sort -u | sed 's|^|./|'
  )

  if [[ "${#pkgs[@]}" -gt 0 ]]; then
    "$gl_bin" run \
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
  echo "Usage: $0 [all|go|fmt|filesize|lint|pre-commit|setup|ensure-tools|ensure-golangci-lint|tla|fetch-tlc|heavy-fuzz|heavy-tlc]" >&2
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
  ensure-golangci-lint)
    cmd_ensure_golangci_lint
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
