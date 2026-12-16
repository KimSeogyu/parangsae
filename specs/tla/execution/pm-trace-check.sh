#!/usr/bin/env bash
# Validate a JSONL execution trace against specs/tla/execution/PmCarrySliceTrace.tla using TLC.
#
# Usage:
#   pm-trace-check.sh [options] <trace.jsonl> [max_slice_qty] [max_retries]
#
# Options:
#   --symbol <SYM>          Filter raw PmCarryEngine trace records to one symbol.
#   --lot-ticks <TICKS>     Positive integer divisor for unhedged_qty (default: 1).
#   --max-slice-qty <N>     MaxSliceQty constant for TLC (default: max(3, max unhedged lots)).
#   --max-retries <N>       MaxRetries constant for TLC (default: 3).
#   --jar <PATH>            Path to tla2tools.jar.
#   --prepend-init          Prepend Init line (Idle, Normal, 0, 0, 0). Default for raw traces.
#   --no-prepend-init       Do not prepend Init line. Default for already-projected traces.
#   --quiet                 Suppress full TLC stdout; print summary and verdict only.
#   -h, --help              Show this help.
#
# Exit codes:
#   0  TRACE ACCEPTED
#   1  TRACE REJECTED (prints first unmatched line)
#   2  Usage, projection, or TLC error
set -euo pipefail

usage() {
  sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
}

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SPEC="${SPEC:-$SCRIPT_DIR}"
JAR="${TLA2TOOLS_JAR:-${JAR:-$HOME/.local/share/mise/installs/http-tla2tools/1.7.4/tla2tools.jar}}"

SYMBOL=""
LOT_TICKS=""
MAX_SLICE_QTY=""
MAX_RETRIES=""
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
    --lot-ticks)
      [ $# -ge 2 ] || { echo "error: --lot-ticks requires a value" >&2; exit 2; }
      LOT_TICKS="$2"; shift 2 ;;
    --lot-ticks=*)
      LOT_TICKS="${1#*=}"; shift ;;
    --max-slice-qty)
      [ $# -ge 2 ] || { echo "error: --max-slice-qty requires a value" >&2; exit 2; }
      MAX_SLICE_QTY="$2"; shift 2 ;;
    --max-slice-qty=*)
      MAX_SLICE_QTY="${1#*=}"; shift ;;
    --max-retries)
      [ $# -ge 2 ] || { echo "error: --max-retries requires a value" >&2; exit 2; }
      MAX_RETRIES="$2"; shift 2 ;;
    --max-retries=*)
      MAX_RETRIES="${1#*=}"; shift ;;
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

if [ "${#POSITIONAL[@]}" -lt 1 ] || [ "${#POSITIONAL[@]}" -gt 3 ]; then
  echo "error: expected <trace.jsonl> [max_slice_qty] [max_retries]" >&2
  usage >&2
  exit 2
fi

TRACE_ARG="${POSITIONAL[0]}"
if [ -z "$MAX_SLICE_QTY" ] && [ "${#POSITIONAL[@]}" -ge 2 ]; then
  MAX_SLICE_QTY="${POSITIONAL[1]}"
fi
if [ -z "$MAX_RETRIES" ] && [ "${#POSITIONAL[@]}" -ge 3 ]; then
  MAX_RETRIES="${POSITIONAL[2]}"
fi
MAX_RETRIES="${MAX_RETRIES:-3}"

if [ ! -f "$TRACE_ARG" ]; then
  echo "error: trace file not found: $TRACE_ARG" >&2
  exit 2
fi
TRACE="$(realpath "$TRACE_ARG")"

if [ ! -f "$SPEC/PmCarrySlice.tla" ] || [ ! -f "$SPEC/PmCarrySliceTrace.tla" ]; then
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

if [ -n "$LOT_TICKS" ]; then
  case "$LOT_TICKS" in
    ''|*[!0-9]*) echo "error: --lot-ticks must be a positive integer, got: $LOT_TICKS" >&2; exit 2 ;;
  esac
  if [ "$LOT_TICKS" -le 0 ]; then
    echo "error: --lot-ticks must be > 0" >&2; exit 2
  fi
fi

if [ -n "$MAX_SLICE_QTY" ]; then
  case "$MAX_SLICE_QTY" in
    ''|*[!0-9]*) echo "error: max_slice_qty must be a positive integer, got: $MAX_SLICE_QTY" >&2; exit 2 ;;
  esac
  if [ "$MAX_SLICE_QTY" -le 0 ]; then
    echo "error: max_slice_qty must be > 0" >&2; exit 2
  fi
fi

case "$MAX_RETRIES" in
  ''|*[!0-9]*) echo "error: max_retries must be a non-negative integer, got: $MAX_RETRIES" >&2; exit 2 ;;
esac

W="$(mktemp -d /tmp/pm-trace.XXXXXX)"
trap 'rm -rf "$W"' EXIT
cp "$SPEC/PmCarrySlice.tla" "$SPEC/PmCarrySliceTrace.tla" "$W/"

# Detect whether the input is a raw PmCarryEngine JSONL trace or already projected.
IS_RAW="$(jq -s '
  if length == 0 then
    error("trace file is empty")
  elif (.[0] | has("symbol") or has("action") or has("step")) then
    "yes"
  else
    "no"
  end
' "$TRACE")" || exit 2
IS_RAW="${IS_RAW%\"}"
IS_RAW="${IS_RAW#\"}"

if [ -n "$SYMBOL" ] || [ -n "$LOT_TICKS" ]; then
  IS_RAW="yes"
fi

if [ "$PREPEND_INIT" = "auto" ]; then
  PREPEND_INIT="$IS_RAW"
fi

LOT_DIV="${LOT_TICKS:-1}"

# Filter (if raw), validate divisibility, project fields, and optionally prepend Init.
jq -c -s \
  --arg symbol "$SYMBOL" \
  --arg is_raw "$IS_RAW" \
  --arg prepend_init "$PREPEND_INIT" \
  --argjson lot_ticks "$LOT_DIV" '
  def project_phase:
    if . == "Completed" or . == "Canceled" then "Idle" else . end;
  def project_mode:
    if . == "EmergencyUnwind" then "Halted" else . end;
  def scale_qty($ticks):
    if ($ticks | type) != "number" then
      error("unhedged_qty must be a number")
    elif ($ticks % $lot_ticks) != 0 then
      error("unhedged_qty \($ticks) is not divisible by lot_ticks \($lot_ticks)")
    else
      ($ticks / $lot_ticks)
    end;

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
  | map({
      phase: (.phase | project_phase),
      risk_mode: (.risk_mode | project_mode),
      halt_epoch: (.halt_epoch | tonumber),
      unhedged_qty: scale_qty(.unhedged_qty),
      retries_used: (.retries_used | tonumber)
    })
  | if $prepend_init == "yes" then
      [{phase: "Idle", risk_mode: "Normal", halt_epoch: 0, unhedged_qty: 0, retries_used: 0}] + .
    else
      .
    end
  | .[]
' "$TRACE" > "$W/projected.jsonl" || exit 2

LINE_COUNT="$(wc -l < "$W/projected.jsonl" | tr -d ' ')"

if [ -z "$MAX_SLICE_QTY" ]; then
  MAX_OBSERVED_QTY="$(jq -s 'map(.unhedged_qty) | max // 0' "$W/projected.jsonl")"
  if [ "$MAX_OBSERVED_QTY" -gt 3 ]; then
    MAX_SLICE_QTY="$MAX_OBSERVED_QTY"
  else
    MAX_SLICE_QTY=3
  fi
fi

EPOCH="$(jq -s 'map(.halt_epoch) | max + 1' "$W/projected.jsonl")"
if [ "$EPOCH" -lt 1 ]; then
  EPOCH=1
fi

jq -rs '
  def rec: "[phase |-> \(.phase|tojson), risk_mode |-> \(.risk_mode|tojson), halt_epoch |-> \(.halt_epoch|tonumber), unhedged_qty |-> \(.unhedged_qty|tonumber), retries_used |-> \(.retries_used|tonumber)]";
  "---- MODULE MCPmCarrySliceTrace ----\nEXTENDS PmCarrySliceTrace\nTraceData == <<\n"
  + (map("  " + rec) | join(",\n")) + "\n>>\n===="' "$W/projected.jsonl" > "$W/MCPmCarrySliceTrace.tla"

cat > "$W/MCPmCarrySliceTrace.cfg" <<EOF
CONSTANTS
  MaxEpoch = $EPOCH
  MaxSliceQty = $MAX_SLICE_QTY
  MaxRetries = $MAX_RETRIES
  TraceLog <- TraceData
INIT TraceInit
NEXT TraceNext
CHECK_DEADLOCK FALSE
INVARIANT TraceNotFullyConsumed
EOF

cd "$W"
set +e
"$JAVA_BIN" -Xmx512m -Djava.io.tmpdir="$W" -cp "$JAR" tlc2.TLC -workers 1 -metadir "$W/meta" \
  -config MCPmCarrySliceTrace.cfg MCPmCarrySliceTrace.tla > tlc.log 2>&1
rc=$?
set -e

if [ "$QUIET" -eq 0 ]; then
  cat tlc.log
fi

DISTINCT="$(sed -n 's/^[0-9]* states generated, \([0-9]*\) distinct states found.*/\1/p' tlc.log | tail -n 1)"

if [ "$rc" -eq 12 ] && grep -q "Invariant TraceNotFullyConsumed is violated" tlc.log; then
  echo "TRACE ACCEPTED (lines=${LINE_COUNT}, distinct_states=${DISTINCT:-?}, max_slice_qty=${MAX_SLICE_QTY}, max_retries=${MAX_RETRIES}, max_epoch=${EPOCH})"
  exit 0
fi

if [ "$rc" -eq 0 ]; then
  d="$(sed -n 's/^The depth of the complete state graph search is \([0-9]*\).*/\1/p' tlc.log | tail -n 1)"
  d="${d:-0}"
  unmatched=$((d + 1))
  bad_line="$(sed -n "${unmatched}p" "$W/projected.jsonl" || true)"
  echo "TRACE REJECTED: first unmatched line ${unmatched} of ${LINE_COUNT} (distinct_states=${DISTINCT:-?}): ${bad_line}"
  exit 1
fi

echo "TLC error (exit $rc)" >&2
if [ "$QUIET" -eq 1 ]; then
  cat tlc.log >&2
fi
exit 2
