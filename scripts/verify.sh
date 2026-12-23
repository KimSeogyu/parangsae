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

CANONICAL_TRIAL_LOG="research/prereg/trials.jsonl"

REALDATA_TEST_PATTERN='RealData'
COURT_WORKLOADS=(etf_cta etf_risk_parity tender)
BENCH_WORKLOADS=(etf_cta etf_risk_parity tender bench_p3)
BENCH_MIN_RUNS=15
FUZZ_TARGETS=(
  "FuzzMulDivMatchesBigRat ./internal/fixed"
  "FuzzParserParse ./internal/event/tender"
  "FuzzParserParse ./internal/event/buyback"
  "FuzzParseFChartXML ./internal/ingest/fchart"
  "FuzzNormalizeXMLToText ./internal/ingest/opendart"
  "FuzzParseEnvBytes ./internal/secrets"
  "FuzzDecodeStreamJSONL ./cmd/parangsae"
)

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

require_trial_log_extends() {
  local commit="$1"
  local name="$2"
  local entry committed size status=0
  if [[ -z "$commit" ]] || ! git rev-parse --verify --quiet "${commit}^{commit}" >/dev/null; then
    echo "trial-log: NOT CHECKED against $name: no such commit in this clone" >&2
    if [[ -n "${CI:-}" ]]; then
      echo "ERROR: trial-log: CI must check out the full history" >&2
      return 1
    fi
    return 0
  fi
  if ! entry="$(git ls-tree "$commit" -- "$CANONICAL_TRIAL_LOG")"; then
    echo "ERROR: trial-log: cannot read the directory of $CANONICAL_TRIAL_LOG at $name: nothing was compared" >&2
    return 1
  fi
  if [[ -z "$entry" ]]; then
    echo "trial-log: ABSENT at $name: no committed rows to compare"
    return 0
  fi
  committed="$(mktemp)"
  if ! git cat-file blob "${commit}:${CANONICAL_TRIAL_LOG}" >"$committed"; then
    echo "ERROR: trial-log: cannot read $CANONICAL_TRIAL_LOG at $name: nothing was compared" >&2
    status=1
  else
    size="$(($(wc -c <"$committed")))"
    if cmp -s "$committed" <(head -c "$size" "$CANONICAL_TRIAL_LOG"); then
      echo "trial-log: OK, all $size bytes at $name are kept"
    else
      echo "ERROR: trial-log: $CANONICAL_TRIAL_LOG at $name is not a byte prefix of the working file: rows were cut or rewritten" >&2
      status=1
    fi
  fi
  rm -f "$committed"
  return "$status"
}

require_single_repo_root() {
  local listed go_mod status=0
  listed="$(mktemp)"
  if ! git ls-files -z --cached --others --exclude-standard -- ':(icase,glob)**/go.mod' ':(exclude)go.mod' >"$listed"; then
    echo "ERROR: trial-log: cannot list the go.mod files of this repository" >&2
    status=1
  fi
  while IFS= read -r -d '' go_mod; do
    if [[ -e "$go_mod" ]] && ! awk '{ gsub(/[\r\v\f]/, " ") } $1 == "module" && $2 == "github.com/KimSeogyu/parangsae" { exit 1 }' "$go_mod"; then
      echo "ERROR: trial-log: $go_mod declares module github.com/KimSeogyu/parangsae again, so its directory would get a second canonical trial log" >&2
      status=1
    fi
  done <"$listed"
  rm -f "$listed"
  return "$status"
}

cmd_trial_log() {
  local base status=0
  if [[ ! -f "$CANONICAL_TRIAL_LOG" || -L "$CANONICAL_TRIAL_LOG" ]]; then
    echo "ERROR: trial-log: $CANONICAL_TRIAL_LOG must exist as a regular file" >&2
    return 1
  fi
  require_single_repo_root || status=1
  base="$(git merge-base HEAD refs/remotes/origin/main 2>/dev/null || true)"
  require_trial_log_extends HEAD HEAD || status=1
  require_trial_log_extends "$base" "the merge base with origin/main" || status=1
  return "$status"
}

run_keeping_trial_log() {
  local snapshot status=0
  snapshot="$(mktemp)"
  cp "$CANONICAL_TRIAL_LOG" "$snapshot"
  "$@" || status=$?
  if ! cmp -s "$snapshot" "$CANONICAL_TRIAL_LOG"; then
    echo "ERROR: trial-log: '$*' changed $CANONICAL_TRIAL_LOG" >&2
    status=1
  fi
  rm -f "$snapshot"
  return "$status"
}

cmd_go() {
  ensure_git_hooks
  cmd_trial_log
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
  run_keeping_trial_log go test -count=1 -race ./...
  echo "realdata: SKIPPED (not requested; run ./scripts/verify.sh realdata)"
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
  (
    cd specs/tla/ledger
    java -XX:+UseParallelGC -Xmx512m -cp "$TLC_JAR" tlc2.TLC \
      -workers 1 \
      -cleanup \
      -config MultiCurrencyPerp.cfg \
      MultiCurrencyPerp.tla
  )
}

cmd_heavy_fuzz() {
  local spec target pkg
  for spec in "${FUZZ_TARGETS[@]}"; do
    read -r target pkg <<<"$spec"
    echo "heavy-fuzz: $target $pkg (${FUZZTIME:-60s})"
    go test -run '^$' -fuzz="^${target}\$" -fuzztime="${FUZZTIME:-60s}" "$pkg"
  done
}

realdata_dir() {
  local dir="${PARANGSAE_REALDATA_DIR:-$ROOT/data/real_run}"
  if [[ ! -d "$dir" ]]; then
    echo "ERROR: real-data directory not found: $dir (set PARANGSAE_REALDATA_DIR)" >&2
    return 1
  fi
  (cd "$dir" && pwd)
}

new_work_dir() {
  WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/parangsae-verify.XXXXXX")"
  trap 'rm -rf "$WORK_DIR"' EXIT
}

workload_args() {
  local dir="$1"
  local workload="$2"
  case "$workload" in
    etf_cta)
      WL_ARGS=(--strategy etf_cta --market KRX_ETF --stream "$dir/etf_dev.jsonl")
      WL_PREREG="$dir/prereg_etf_cta.md"
      ;;
    etf_risk_parity)
      WL_ARGS=(--strategy etf_risk_parity --market KRX_ETF --stream "$dir/etf_dev.jsonl")
      WL_PREREG="$dir/prereg_etf_risk_parity.md"
      ;;
    tender)
      WL_ARGS=(--strategy tender --market KRX_KOSPI --stream "$dir/tender_dev_kis.jsonl")
      WL_PREREG="$dir/prereg_tender.md"
      ;;
    bench_p3)
      WL_ARGS=(--strategy etf_cta --market KRX_ETF --stream "$WORK_DIR/fixture/bench_p3.jsonl")
      WL_PREREG="$WORK_DIR/fixture/prereg_bench_p3.md"
      ;;
    *)
      echo "ERROR: unknown court workload $workload" >&2
      return 1
      ;;
  esac
}

run_court_receipt() {
  local bin="$1"
  local dir="$2"
  local workload="$3"
  local receipt="$4"
  local run_dir rc start end now
  run_dir="$(mktemp -d "$WORK_DIR/run.XXXXXX")"
  workload_args "$dir" "$workload"
  rm -f "$receipt"
  rc=0
  now="${EPOCHREALTIME:-0}"
  start="${now//[!0-9]/}"
  "$bin" court "${WL_ARGS[@]}" --prereg "$WL_PREREG" --hypothesis "verify_${workload}" \
    --scratch-trial-log "$run_dir/trials.jsonl" --receipt-out "$receipt" >"$run_dir/court.log" 2>&1 || rc=$?
  now="${EPOCHREALTIME:-0}"
  end="${now//[!0-9]/}"
  LAST_RUN_US=$((end - start))
  if [[ "$rc" -ne 1 && "$rc" -ne 4 ]] || [[ ! -s "$receipt" ]]; then
    echo "ERROR: court $workload with $bin exited $rc without a receipt" >&2
    tail -n 20 "$run_dir/court.log" >&2
    return 1
  fi
  rm -rf "$run_dir"
}

build_current_binary() {
  go build -o "$1" ./cmd/parangsae
}

build_base_binary() {
  local base="$1"
  local out="$2"
  if [[ -f "$base" && -x "$base" ]]; then
    cp "$base" "$out"
    return 0
  fi
  if ! git rev-parse --verify --quiet "${base}^{commit}" >/dev/null; then
    echo "ERROR: base '$base' is neither an executable nor a git commit" >&2
    return 1
  fi
  mkdir -p "$WORK_DIR/base_src"
  git archive --format=tar "$base" | tar -x -C "$WORK_DIR/base_src"
  (cd "$WORK_DIR/base_src" && go build -o "$out" ./cmd/parangsae)
}

cmd_realdata() {
  local dir tests log status t
  dir="$(realdata_dir)"
  tests="$(go test -list "$REALDATA_TEST_PATTERN" ./cmd/parangsae | grep -E "$REALDATA_TEST_PATTERN" || true)"
  if [[ -z "$tests" ]]; then
    echo "ERROR: no tests match $REALDATA_TEST_PATTERN in ./cmd/parangsae" >&2
    return 1
  fi
  log="$(mktemp "${TMPDIR:-/tmp}/parangsae-realdata.XXXXXX")"
  status=0
  go test -count=1 -v -run "$REALDATA_TEST_PATTERN" ./cmd/parangsae -args -realdata="$dir" >"$log" 2>&1 || status=$?
  awk '/^ +[A-Za-z0-9_]+_test\.go:[0-9]+: /{show=1; print; next} show && /^        /{print; next} {show=0}' "$log"
  for t in $tests; do
    if grep -q "^--- PASS: $t " "$log"; then
      echo "realdata: PASS $t"
    elif grep -q "^--- FAIL: $t " "$log"; then
      echo "realdata: FAIL $t"
      status=1
    else
      echo "realdata: NOT RUN $t (skipped or missing)"
      status=1
    fi
  done
  echo "realdata: dir=$dir log=$log"
  return "$status"
}

cmd_receipts() {
  local base="${1:-}"
  local dir workload status=0
  if [[ -z "$base" ]]; then
    echo "ERROR: usage: $0 receipts <base-git-ref|base-binary>" >&2
    return 2
  fi
  dir="$(realdata_dir)"
  new_work_dir
  build_base_binary "$base" "$WORK_DIR/base"
  build_current_binary "$WORK_DIR/current"
  for workload in "${COURT_WORKLOADS[@]}"; do
    run_court_receipt "$WORK_DIR/base" "$dir" "$workload" "$WORK_DIR/base_$workload.json" || { status=1; continue; }
    run_court_receipt "$WORK_DIR/current" "$dir" "$workload" "$WORK_DIR/current_$workload.json" || { status=1; continue; }
    if same_judgement "$WORK_DIR/base_$workload.json" "$WORK_DIR/current_$workload.json"; then
      echo "receipts: IDENTICAL $workload (provenance.code_version and trial_log.record_sha256 not compared)"
    else
      echo "receipts: DIFFERENT $workload"
      diff "$WORK_DIR/base_$workload.json" "$WORK_DIR/current_$workload.json" | head -n 40 || true
      status=1
    fi
  done
  return "$status"
}

RECEIPT_IDENTITY_FIELDS='^ *"(code_version|record_sha256)": '

same_judgement() {
  cmp -s <(grep -vE "$RECEIPT_IDENTITY_FIELDS" "$1") <(grep -vE "$RECEIPT_IDENTITY_FIELDS" "$2")
}

median_of() {
  sort -n "$1" | awk '{a[NR] = $1} END {print a[int((NR + 1) / 2)]}'
}

bump_counter() {
  echo $(($(cat "$1") + 1)) >"$1"
}

cmd_bench() {
  local base="${1:-}"
  local dir runs cpus procs workload r k i med own status=0
  local -a labels bins
  dir="$(realdata_dir)"
  runs="${BENCH_RUNS:-$BENCH_MIN_RUNS}"
  if [[ ! "$runs" =~ ^[0-9]+$ ]] || [[ "$runs" -lt "$BENCH_MIN_RUNS" ]]; then
    echo "ERROR: BENCH_RUNS must be an integer >= $BENCH_MIN_RUNS (got $runs)" >&2
    return 2
  fi
  if [[ -z "${EPOCHREALTIME:-}" ]]; then
    echo "ERROR: bench needs bash >= 5 for EPOCHREALTIME millisecond timing" >&2
    return 1
  fi
  new_work_dir
  build_current_binary "$WORK_DIR/current"
  labels=(current)
  bins=("$WORK_DIR/current")
  if [[ -n "$base" ]]; then
    build_base_binary "$base" "$WORK_DIR/base"
    labels=(base current)
    bins=("$WORK_DIR/base" "$WORK_DIR/current")
  fi
  mkdir -p "$WORK_DIR/fixture"
  if ! go test -count=1 -run '^TestWP11BenchFixtureExercisesEveryP3Run$' ./cmd/parangsae -args -benchfixture="$WORK_DIR/fixture" >"$WORK_DIR/fixture.log" 2>&1; then
    cat "$WORK_DIR/fixture.log" >&2
    return 1
  fi
  cpus="$(getconf _NPROCESSORS_ONLN)"
  echo "bench: same_as column ignores provenance.code_version and trial_log.record_sha256; determinism compares every byte"
  echo "bench: $runs interleaved runs after 1 warm-up per binary and workload; fresh trial log per run; wall time of the court process only; GOGC=${GOGC:-unset(100)}; realdata=$dir"
  for procs in "$cpus" 2; do
    export GOMAXPROCS="$procs"
    for workload in "${BENCH_WORKLOADS[@]}"; do
      for i in "${!bins[@]}"; do
        run_court_receipt "${bins[$i]}" "$dir" "$workload" "$WORK_DIR/warm_${i}_$workload.json" || return 1
        : >"$WORK_DIR/ms_${i}_$workload"
        echo 0 >"$WORK_DIR/own_${i}_$workload"
        echo 0 >"$WORK_DIR/ref_${i}_$workload"
      done
    done
    for ((r = 0; r < runs; r++)); do
      for workload in "${BENCH_WORKLOADS[@]}"; do
        for k in "${!bins[@]}"; do
          i="$k"
          if ((r % 2 == 1)); then
            i=$((${#bins[@]} - 1 - k))
          fi
          run_court_receipt "${bins[$i]}" "$dir" "$workload" "$WORK_DIR/run.json" || return 1
          echo $((LAST_RUN_US / 1000)) >>"$WORK_DIR/ms_${i}_$workload"
          if cmp -s "$WORK_DIR/run.json" "$WORK_DIR/warm_${i}_$workload.json"; then
            bump_counter "$WORK_DIR/own_${i}_$workload"
          fi
          if same_judgement "$WORK_DIR/run.json" "$WORK_DIR/warm_0_$workload.json"; then
            bump_counter "$WORK_DIR/ref_${i}_$workload"
          fi
        done
      done
    done
    printf '%-10s %-16s %-8s %10s %8s %14s %16s\n' GOMAXPROCS workload binary median_ms min_ms deterministic "same_as_${labels[0]}"
    for workload in "${BENCH_WORKLOADS[@]}"; do
      for i in "${!bins[@]}"; do
        med="$(median_of "$WORK_DIR/ms_${i}_$workload")"
        own="$(cat "$WORK_DIR/own_${i}_$workload")"
        echo "$med" >"$WORK_DIR/median_${i}_$workload"
        printf '%-10s %-16s %-8s %10s %8s %14s %16s\n' "$procs" "$workload" "${labels[$i]}" "$med" \
          "$(sort -n "$WORK_DIR/ms_${i}_$workload" | head -n 1)" "$own/$runs" "$(cat "$WORK_DIR/ref_${i}_$workload")/$runs"
        if [[ "$own" -ne "$runs" ]]; then
          echo "ERROR: $workload on ${labels[$i]} produced non-deterministic receipts" >&2
          status=1
        fi
      done
      if [[ "${#bins[@]}" -eq 2 ]]; then
        awk -v b="$(cat "$WORK_DIR/median_0_$workload")" -v c="$(cat "$WORK_DIR/median_1_$workload")" -v p="$procs" -v w="$workload" \
          'BEGIN { if (c > 0) printf "%-10s %-16s speedup base/current = %.2fx\n", p, w, b / c }'
      fi
    done
  done
  unset GOMAXPROCS
  return "$status"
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
  echo "Usage: $0 [all|go|fmt|filesize|trial-log|lint|pre-commit|setup|ensure-tools|ensure-golangci-lint|tla|fetch-tlc|heavy-fuzz|heavy-tlc|realdata|receipts <base>|bench [<base>]]" >&2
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
  trial-log)
    cmd_trial_log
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
  realdata)
    cmd_realdata
    ;;
  receipts)
    cmd_receipts "${2:-}"
    ;;
  bench)
    cmd_bench "${2:-}"
    ;;
  *)
    usage
    ;;
esac
