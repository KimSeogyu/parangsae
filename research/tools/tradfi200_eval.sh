#!/usr/bin/env bash
# Deterministic zero-Python evaluation lever for the 200-signal Binance TradFi engine.
#
# Enforces hard Holdout fences (< 2026-11-01 TradFi, holdout_files = 0), runs Stage A
# (Yahoo RTH multi-year CPCV, exact CSCV S=16, 184->7 Effective Rank), Stage B
# (Binance TradFi Dev Headline/Stress + all 6 mandatory ablations), and verifies
# release benchmark latency.
#
# Usage:
#   research/tools/tradfi200_eval.sh [--data-root <path>] [--out-json <path>] [--stage all|a|b] [--with-bench]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"

DATA_ROOT="${TRADFI200_DATA_ROOT:-}"
OUT_JSON=""
STAGE="all"
WITH_BENCH=0

while [ $# -gt 0 ]; do
  case "$1" in
    --data-root)
      DATA_ROOT="$2"; shift 2 ;;
    --out-json)
      OUT_JSON="$2"; shift 2 ;;
    --stage)
      STAGE="$2"; shift 2 ;;
    --with-bench)
      WITH_BENCH=1; shift ;;
    -h|--help)
      sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'
      exit 0 ;;
    *)
      echo "error: unknown argument: $1" >&2
      exit 2 ;;
  esac
done

if [ -z "$DATA_ROOT" ]; then
  if [ -d "$REPO_ROOT/data/paper_lab/yahoo" ]; then
    DATA_ROOT="$REPO_ROOT/data"
  elif [ -d "/home/agent/.gemini/antigravity/scratch/parangsae/data/paper_lab/yahoo" ]; then
    DATA_ROOT="/home/agent/.gemini/antigravity/scratch/parangsae/data"
  else
    echo "error: could not locate data root; pass --data-root <path>" >&2
    exit 2
  fi
fi

# Shell-level Holdout fence guard before invoking Rust binary.
case "$DATA_ROOT" in
  *holdout_tradfi8_2026_11*|*holdout_ts_pm2_2026_11*|*holdout_ts_pm2_r2_2026_12*|*holdout_2025_2026*)
    echo "error: forbidden holdout path refused: $DATA_ROOT" >&2
    exit 2 ;;
esac

cd "$REPO_ROOT"

CMD=(cargo run --release -p parangsae-backtest --bin tradfi200_eval -- --data-root "$DATA_ROOT" --stage "$STAGE")
if [ -n "$OUT_JSON" ]; then
  CMD+=(--out-json "$OUT_JSON")
fi

if command -v sto-heavy >/dev/null 2>&1; then
  sto-heavy -- "${CMD[@]}"
else
  "${CMD[@]}"
fi

if [ -n "$OUT_JSON" ] && command -v jq >/dev/null 2>&1; then
  HF="$(jq -r '.holdout_files' "$OUT_JSON")"
  MAX_TS="$(jq -r '.max_ts_us' "$OUT_JSON")"
  FENCE="$(jq -r '.tradfi_fence_us' "$OUT_JSON")"
  if [ "$HF" != "0" ] || [ "$MAX_TS" -ge "$FENCE" ]; then
    echo "error: post-run fence audit failed (holdout_files=$HF max_ts_us=$MAX_TS fence=$FENCE)" >&2
    exit 1
  fi
  echo "[jq-verify] holdout_files=$HF max_ts_us=$MAX_TS < fence=$FENCE (OK)"
fi

if [ "$WITH_BENCH" -eq 1 ]; then
  if command -v sto-heavy >/dev/null 2>&1; then
    sto-heavy -- cargo run --release -p parangsae-backtest --bin tradfi200_bench
  else
    cargo run --release -p parangsae-backtest --bin tradfi200_bench
  fi
fi
