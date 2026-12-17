#!/usr/bin/env bash
# Validate a JSONL signal aggregation trace against specs/tla/signals/SignalAggregationTrace.tla using TLC.
#
# Usage:
#   signal-trace-check.sh [options] <trace.jsonl>
#
# Options:
#   --symbol <SYM>                Filter raw trace records to one symbol.
#   --min-active-families <N>     Minimum active families threshold (default: 2).
#   --conflict-floor-bps <BPS>    Minimum agreement_bps before SignalConflict (default: 3000).
#   --max-crashes <N>             MaxCrashes constant for TLC (default: auto from trace, min 1).
#   --jar <PATH>                  Path to tla2tools.jar.
#   --prepend-init                Prepend initial Idle line. Default for raw traces.
#   --no-prepend-init             Do not prepend initial Idle line. Default for projected traces.
#   --quiet                       Suppress full TLC stdout; print summary and verdict only.
#   -h, --help                    Show this help.
#
# Exit codes:
#   0  TRACE ACCEPTED
#   1  TRACE REJECTED (prints first unmatched line)
#   2  Usage, projection, or TLC error
set -euo pipefail

usage() {
  sed -n '2,22p' "$0" | sed 's/^# \{0,1\}//'
}

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SPEC="${SPEC:-$SCRIPT_DIR}"
JAR="${TLA2TOOLS_JAR:-${JAR:-$HOME/.local/share/mise/installs/http-tla2tools/1.7.4/tla2tools.jar}}"

SYMBOL=""
MIN_ACTIVE_FAMILIES=2
CONFLICT_FLOOR_BPS=3000
MAX_CRASHES=""
PREPEND_INIT="auto"
QUIET=0
POSITIONAL=()

while [ $# -gt 0 ]; do
  case "$1" in
    --symbol)
      [ $# -ge 2 ] || { echo "error: --symbol requires a value" >&2; exit 2; }
      SYMBOL="$2"; shift 2 ;;
    --symbol=*)
      SYMBOL="${1#*=}"; shift ;;
    --min-active-families)
      [ $# -ge 2 ] || { echo "error: --min-active-families requires a value" >&2; exit 2; }
      MIN_ACTIVE_FAMILIES="$2"; shift 2 ;;
    --min-active-families=*)
      MIN_ACTIVE_FAMILIES="${1#*=}"; shift ;;
    --conflict-floor-bps)
      [ $# -ge 2 ] || { echo "error: --conflict-floor-bps requires a value" >&2; exit 2; }
      CONFLICT_FLOOR_BPS="$2"; shift 2 ;;
    --conflict-floor-bps=*)
      CONFLICT_FLOOR_BPS="${1#*=}"; shift ;;
    --max-crashes)
      [ $# -ge 2 ] || { echo "error: --max-crashes requires a value" >&2; exit 2; }
      MAX_CRASHES="$2"; shift 2 ;;
    --max-crashes=*)
      MAX_CRASHES="${1#*=}"; shift ;;
    --jar)
      [ $# -ge 2 ] || { echo "error: --jar requires a value" >&2; exit 2; }
      JAR="$2"; shift 2 ;;
    --jar=*)
      JAR="${1#*=}"; shift ;;
    --prepend-init)
      PREPEND_INIT="yes"; shift ;;
    --no-prepend-init)
      PREPEND_INIT="no"; shift ;;
    --quiet)
      QUIET=1; shift ;;
    -h|--help)
      usage; exit 0 ;;
    --)
      shift
      while [ $# -gt 0 ]; do POSITIONAL+=("$1"); shift; done ;;
    -*)
      echo "error: unknown option: $1" >&2; usage >&2; exit 2 ;;
    *)
      POSITIONAL+=("$1"); shift ;;
  esac
done

if [ "${#POSITIONAL[@]}" -ne 1 ]; then
  echo "error: expected <trace.jsonl>" >&2
  usage >&2
  exit 2
fi

TRACE_ARG="${POSITIONAL[0]}"
if [ ! -f "$TRACE_ARG" ]; then
  echo "error: trace file not found: $TRACE_ARG" >&2
  exit 2
fi
TRACE="$(realpath "$TRACE_ARG")"

if [ ! -f "$SPEC/SignalAggregation.tla" ] || [ ! -f "$SPEC/SignalAggregationTrace.tla" ]; then
  echo "error: TLA+ specs not found in $SPEC" >&2
  exit 2
fi
if [ ! -f "$JAR" ]; then
  echo "error: tla2tools.jar not found at $JAR" >&2
  exit 2
fi
if ! command -v jq >/dev/null 2>&1; then
  echo "error: jq not found in PATH" >&2
  exit 2
fi

resolve_java() {
  if [ -n "${JAVA:-}" ] && [ -x "$JAVA" ]; then
    echo "$JAVA"
    return 0
  fi
  if command -v java >/dev/null 2>&1 && java -version >/dev/null 2>&1; then
    command -v java
    return 0
  fi
  if [ -x "$HOME/.local/share/mise/installs/java/temurin-latest/bin/java" ]; then
    echo "$HOME/.local/share/mise/installs/java/temurin-latest/bin/java"
    return 0
  fi
  local candidate
  for candidate in "$HOME"/.local/share/mise/installs/java/*/bin/java; do
    if [ -x "$candidate" ]; then
      echo "$candidate"
      return 0
    fi
  done
  return 1
}

JAVA_BIN="$(resolve_java)" || { echo "error: working java executable not found" >&2; exit 2; }

case "$MIN_ACTIVE_FAMILIES" in
  ''|*[!0-9]*) echo "error: --min-active-families must be a positive integer" >&2; exit 2 ;;
esac
if [ "$MIN_ACTIVE_FAMILIES" -le 0 ]; then
  echo "error: --min-active-families must be > 0" >&2; exit 2
fi

case "$CONFLICT_FLOOR_BPS" in
  ''|*[!0-9]*) echo "error: --conflict-floor-bps must be in 0..10000" >&2; exit 2 ;;
esac
if [ "$CONFLICT_FLOOR_BPS" -gt 10000 ]; then
  echo "error: --conflict-floor-bps must be <= 10000" >&2; exit 2
fi

if [ -n "$MAX_CRASHES" ]; then
  case "$MAX_CRASHES" in
    ''|*[!0-9]*) echo "error: --max-crashes must be a non-negative integer" >&2; exit 2 ;;
  esac
fi

W="$(mktemp -d /tmp/signal-trace.XXXXXX)"
trap 'rm -rf "$W"' EXIT
cp "$SPEC/SignalAggregation.tla" "$SPEC/SignalAggregationTrace.tla" "$W/"

# Detect whether the input is a raw Rust bar/decision JSONL trace or already projected.
IS_RAW="$(jq -s '
  if length == 0 then
    error("trace file is empty")
  elif (.[0] | has("target_ticks") or has("decision_ts") or has("bar_close_time") or has("event") or has("symbol")) then
    "yes"
  else
    "no"
  end
' "$TRACE")" || exit 2
IS_RAW="${IS_RAW%\"}"
IS_RAW="${IS_RAW#\"}"

if [ -n "$SYMBOL" ]; then
  IS_RAW="yes"
fi

if [ "$PREPEND_INIT" = "auto" ]; then
  PREPEND_INIT="$IS_RAW"
fi

# Project raw Rust bar-level traces or validate already-projected phase traces.
jq -c -s \
  --arg symbol "$SYMBOL" \
  --arg is_raw "$IS_RAW" \
  --arg prepend_init "$PREPEND_INIT" \
  --argjson min_active "$MIN_ACTIVE_FAMILIES" \
  --argjson conflict_floor "$CONFLICT_FLOOR_BPS" '
  def target_dir($t):
    if ($t | type) == "string" then $t
    elif $t > 0 then "Long"
    elif $t < 0 then "Short"
    else "Flat"
    end;

  def map_flat_reason($r):
    if $r == null or $r == "None" then "None"
    elif ($r | startswith("RuleVeto")) then "RuleVeto"
    elif $r == "SessionClosed" or $r == "StandDown" or $r == "RegimeStandDown" then "StandDown"
    elif $r == "InsufficientFamilies" or $r == "QuorumLoss" then "QuorumLoss"
    elif ($r | startswith("SignalConflict")) then "SignalConflict"
    elif $r == "HoldDeadband" or $r == "ExitHysteresis" or $r == "RuleDampenedToZero" or $r == "ZeroSignal" or $r == "DeadbandOrZero" then "DeadbandOrZero"
    else error("unknown flat_reason: \($r)")
    end;

  def init_line:
    {
      phase: "Idle",
      watermark_seq: 0,
      max_avail_ts: 0,
      eval_active: 0,
      agreement_class: "None",
      rule_veto: false,
      regime_permission: "Allow",
      target: "None",
      flat_reason: "None",
      committed_target: "Uncommitted",
      emit_count: 0
    };

  (if $symbol != "" then
     map(select(.symbol == $symbol))
   elif $is_raw == "yes" and (.[0] | has("symbol")) then
     (map(.symbol) | unique) as $syms
     | if ($syms | length) > 1 then
         error("multi-symbol trace requires --symbol <SYM> (found: \($syms | join(", ")))")
       else
         .
       end
   else
     .
   end)
  | if length == 0 then
      error("no trace records matched (symbol=\($symbol))")
    else
      .
    end
  | if $is_raw == "no" then
      (if $prepend_init == "yes" then [init_line] + . else . end)
    else
      # Expand raw bar-level Rust decision events into observed SignalAggregationTrace lines.
      reduce .[] as $row (
        {
          lines: (if $prepend_init == "yes" then [init_line] else [] end),
          committed: {},
          emits: {}
        };
        ($row.watermark_seq | tonumber) as $seq
        | ($seq | tostring) as $skey
        | ($row.event // "Commit") as $ev
        | ($row.rule_veto // false) as $veto
        | ($row.regime_permission // "Allow") as $perm
        | (if ($row | has("target_ticks")) then target_dir($row.target_ticks)
           elif ($row | has("target")) then target_dir($row.target)
           else error("row missing target_ticks/target")
           end) as $tdir
        | map_flat_reason($row.flat_reason // "None") as $reason
        | (if ($row | has("bar_close_time")) and ($row | has("decision_ts")) then
             if ($row.bar_close_time | tonumber) <= ($row.decision_ts | tonumber) then $seq
             else ($seq + 1)
             end
           else
             ($row.max_avail_ts // $seq | tonumber)
           end) as $avail_ts
        | ($row.active_families // 0 | tonumber) as $raw_active
        | ($row.agreement_bps // 0 | tonumber) as $raw_ag
        | (if $veto or $perm == "StandDown" then 0
           elif $raw_active < $min_active then
             (if $raw_active <= 0 then 0 else 1 end)
           else 2
           end) as $proj_active
        | (if $proj_active == 0 then "None"
           elif $proj_active < 2 then "Aligned"
           elif $raw_ag < $conflict_floor then "Conflict"
           else "Aligned"
           end) as $ag_class
        | (if $ev == "DuplicateReplay" then
             (.committed[$skey] // "Uncommitted") as $prev_c
             | (.emits[$skey] // 0) as $prev_e
             | ($row.committed_target // $tdir) as $obs_c
             | ($row.emit_count // $prev_e | tonumber) as $obs_e
             | .lines += [{
                 phase: "Idle",
                 watermark_seq: $seq,
                 max_avail_ts: (if $avail_ts > $seq then $avail_ts else 0 end),
                 eval_active: 0,
                 agreement_class: "None",
                 rule_veto: false,
                 regime_permission: "Allow",
                 target: "None",
                 flat_reason: "None",
                 committed_target: $obs_c,
                 emit_count: $obs_e
               }]
           elif $ev == "CrashReplayAfterCommit" then
             # Model a crash after commit (before ack) followed by re-evaluation and
             # idempotent re-commit on the same watermark_seq.
             (.committed[$skey] // "Uncommitted") as $prev_c
             | (.emits[$skey] // 0) as $prev_e
             | ($row.committed_target // (if $prev_c == "Uncommitted" then $tdir else $prev_c end)) as $obs_c
             | ($row.emit_count // (if $prev_e == 0 then 1 else $prev_e end) | tonumber) as $obs_e
             | .lines += [
                 {
                   phase: "Collecting",
                   watermark_seq: $seq,
                   max_avail_ts: 0,
                   eval_active: 0,
                   agreement_class: "None",
                   rule_veto: false,
                   regime_permission: "Allow",
                   target: "None",
                   flat_reason: "None",
                   committed_target: $prev_c,
                   emit_count: $prev_e
                 },
                 {
                   phase: "Evaluated",
                   watermark_seq: $seq,
                   max_avail_ts: (if $avail_ts > $seq then $avail_ts elif $proj_active == 0 then 0 else $avail_ts end),
                   eval_active: $proj_active,
                   agreement_class: $ag_class,
                   rule_veto: $veto,
                   regime_permission: $perm,
                   target: $tdir,
                   flat_reason: $reason,
                   committed_target: $prev_c,
                   emit_count: $prev_e
                 },
                 {
                   phase: "Committed",
                   watermark_seq: $seq,
                   max_avail_ts: (if $avail_ts > $seq then $avail_ts elif $proj_active == 0 then 0 else $avail_ts end),
                   eval_active: $proj_active,
                   agreement_class: $ag_class,
                   rule_veto: $veto,
                   regime_permission: $perm,
                   target: $tdir,
                   flat_reason: $reason,
                   committed_target: $obs_c,
                   emit_count: $obs_e
                 },
                 {
                   phase: "Idle",
                   watermark_seq: $seq,
                   max_avail_ts: 0,
                   eval_active: 0,
                   agreement_class: "None",
                   rule_veto: false,
                   regime_permission: "Allow",
                   target: "None",
                   flat_reason: "None",
                   committed_target: $obs_c,
                   emit_count: $obs_e
                 }
               ]
             | .committed[$skey] = $obs_c
             | .emits[$skey] = $obs_e
           elif $ev == "CommitHoldAck" then
             # Commit without transitioning to Idle yet (used immediately before CrashReplayAfterCommit).
             (.committed[$skey] // "Uncommitted") as $prev_c
             | (.emits[$skey] // 0) as $prev_e
             | ($row.committed_target // (if $prev_c == "Uncommitted" then $tdir else $prev_c end)) as $obs_c
             | ($row.emit_count // (if $prev_e == 0 then 1 else $prev_e end) | tonumber) as $obs_e
             | .lines += [
                 {
                   phase: "Collecting",
                   watermark_seq: $seq,
                   max_avail_ts: 0,
                   eval_active: 0,
                   agreement_class: "None",
                   rule_veto: false,
                   regime_permission: "Allow",
                   target: "None",
                   flat_reason: "None",
                   committed_target: $prev_c,
                   emit_count: $prev_e
                 },
                 {
                   phase: "Evaluated",
                   watermark_seq: $seq,
                   max_avail_ts: (if $avail_ts > $seq then $avail_ts elif $proj_active == 0 then 0 else $avail_ts end),
                   eval_active: $proj_active,
                   agreement_class: $ag_class,
                   rule_veto: $veto,
                   regime_permission: $perm,
                   target: $tdir,
                   flat_reason: $reason,
                   committed_target: $prev_c,
                   emit_count: $prev_e
                 },
                 {
                   phase: "Committed",
                   watermark_seq: $seq,
                   max_avail_ts: (if $avail_ts > $seq then $avail_ts elif $proj_active == 0 then 0 else $avail_ts end),
                   eval_active: $proj_active,
                   agreement_class: $ag_class,
                   rule_veto: $veto,
                   regime_permission: $perm,
                   target: $tdir,
                   flat_reason: $reason,
                   committed_target: $obs_c,
                   emit_count: $obs_e
                 }
               ]
             | .committed[$skey] = $obs_c
             | .emits[$skey] = $obs_e
           elif $ev == "Commit" then
             (.committed[$skey] // "Uncommitted") as $prev_c
             | (.emits[$skey] // 0) as $prev_e
             | ($row.committed_target // (if $prev_c == "Uncommitted" then $tdir else $prev_c end)) as $obs_c
             | ($row.emit_count // (if $prev_e == 0 then 1 else $prev_e end) | tonumber) as $obs_e
             | .lines += [
                 {
                   phase: "Collecting",
                   watermark_seq: $seq,
                   max_avail_ts: 0,
                   eval_active: 0,
                   agreement_class: "None",
                   rule_veto: false,
                   regime_permission: "Allow",
                   target: "None",
                   flat_reason: "None",
                   committed_target: $prev_c,
                   emit_count: $prev_e
                 },
                 {
                   phase: "Evaluated",
                   watermark_seq: $seq,
                   max_avail_ts: (if $avail_ts > $seq then $avail_ts elif $proj_active == 0 then 0 else $avail_ts end),
                   eval_active: $proj_active,
                   agreement_class: $ag_class,
                   rule_veto: $veto,
                   regime_permission: $perm,
                   target: $tdir,
                   flat_reason: $reason,
                   committed_target: $prev_c,
                   emit_count: $prev_e
                 },
                 {
                   phase: "Committed",
                   watermark_seq: $seq,
                   max_avail_ts: (if $avail_ts > $seq then $avail_ts elif $proj_active == 0 then 0 else $avail_ts end),
                   eval_active: $proj_active,
                   agreement_class: $ag_class,
                   rule_veto: $veto,
                   regime_permission: $perm,
                   target: $tdir,
                   flat_reason: $reason,
                   committed_target: $obs_c,
                   emit_count: $obs_e
                 },
                 {
                   phase: "Idle",
                   watermark_seq: $seq,
                   max_avail_ts: 0,
                   eval_active: 0,
                   agreement_class: "None",
                   rule_veto: false,
                   regime_permission: "Allow",
                   target: "None",
                   flat_reason: "None",
                   committed_target: $obs_c,
                   emit_count: $obs_e
                 }
               ]
             | .committed[$skey] = $obs_c
             | .emits[$skey] = $obs_e
           else
             error("unknown trace event: \($ev)")
           end)
      ) | .lines
    end
  | .[]
' "$TRACE" > "$W/projected.jsonl" || exit 2

LINE_COUNT="$(wc -l < "$W/projected.jsonl" | tr -d ' ')"

TRACE_SYM="${SYMBOL:-}"
if [ -z "$TRACE_SYM" ]; then
  TRACE_SYM="$(jq -rs '.[0].symbol // "TRACE"' "$TRACE")"
fi

MAX_SEQ="$(jq -s 'map(.watermark_seq) | max // 1' "$W/projected.jsonl")"
if [ "$MAX_SEQ" -lt 1 ]; then
  MAX_SEQ=1
fi

if [ -z "$MAX_CRASHES" ]; then
  CRASH_EVENTS="$(jq -s '[.[] | select((.event // "") == "CrashReplayAfterCommit")] | length' "$TRACE" 2>/dev/null || echo 1)"
  if [ "$CRASH_EVENTS" -lt 1 ]; then
    MAX_CRASHES=1
  else
    MAX_CRASHES="$CRASH_EVENTS"
  fi
fi

jq -rs --arg sym "$TRACE_SYM" '
  def rec:
    "[phase |-> \(.phase|tojson), watermark_seq |-> \(.watermark_seq|tonumber), max_avail_ts |-> \(.max_avail_ts|tonumber), eval_active |-> \(.eval_active|tonumber), agreement_class |-> \(.agreement_class|tojson), rule_veto |-> \(if .rule_veto then "TRUE" else "FALSE" end), regime_permission |-> \(.regime_permission|tojson), target |-> \(.target|tojson), flat_reason |-> \(.flat_reason|tojson), committed_target |-> \(.committed_target|tojson), emit_count |-> \(.emit_count|tonumber)]";
  "---- MODULE MCSignalAggregationTrace ----\nEXTENDS SignalAggregationTrace\nTraceSyms == {\($sym|tojson)}\nTraceSymVal == \($sym|tojson)\nTraceData == <<\n"
  + (map("  " + rec) | join(",\n")) + "\n>>\n===="
' "$W/projected.jsonl" > "$W/MCSignalAggregationTrace.tla"

cat > "$W/MCSignalAggregationTrace.cfg" <<EOF
CONSTANTS
  Symbols <- TraceSyms
  TraceSym <- TraceSymVal
  NumFamilies = 3
  MinActiveFamilies = 2
  ConflictFloorBps = $CONFLICT_FLOOR_BPS
  MaxSeq = $MAX_SEQ
  MaxCrashes = $MAX_CRASHES
  TraceLog <- TraceData
INIT TraceInit
NEXT TraceNext
CHECK_DEADLOCK FALSE
INVARIANT TraceNotFullyConsumed
EOF

cd "$W"
set +e
"$JAVA_BIN" -XX:+UseParallelGC -Xmx512m -Djava.io.tmpdir="$W" -cp "$JAR" tlc2.TLC \
  -workers 1 -metadir "$W/meta" \
  -config MCSignalAggregationTrace.cfg MCSignalAggregationTrace.tla > tlc.log 2>&1
rc=$?
set -e

if [ "$QUIET" -eq 0 ]; then
  cat tlc.log
fi

DISTINCT="$(sed -n 's/^[0-9]* states generated, \([0-9]*\) distinct states found.*/\1/p' tlc.log | tail -n 1)"

if [ "$rc" -eq 12 ] && grep -q "Invariant TraceNotFullyConsumed is violated" tlc.log; then
  echo "TRACE ACCEPTED (symbol=${TRACE_SYM}, lines=${LINE_COUNT}, distinct_states=${DISTINCT:-?}, max_seq=${MAX_SEQ}, conflict_floor_bps=${CONFLICT_FLOOR_BPS})"
  exit 0
fi

if [ "$rc" -eq 0 ]; then
  d="$(sed -n 's/^The depth of the complete state graph search is \([0-9]*\).*/\1/p' tlc.log | tail -n 1)"
  d="${d:-0}"
  echo "TRACE REJECTED (symbol=${TRACE_SYM}, lines=${LINE_COUNT}, search_depth=${d}, distinct_states=${DISTINCT:-?})"
  exit 1
fi

echo "TLC error (exit $rc)" >&2
if [ "$QUIET" -eq 1 ]; then
  cat tlc.log >&2
fi
exit 2
