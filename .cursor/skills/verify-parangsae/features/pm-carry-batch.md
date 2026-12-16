# PM1 multi-symbol carry batch

`pm_carry_batch` evaluates one multi-symbol Portfolio Margin carry configuration over local Parquet tapes, appends trial records to a specified `trials.jsonl`, writes a canonical JSON report with embedded `gate_verdict`, and prints `<run_id> <digest> <report_path> <verdict>`.

## Sub-features

- `pm-holdout-lock` refuses any `--to` date on or after `2025-10-01` unless `--unlock-holdout` is passed.
- `pm-dev-run` runs a bounded Dev window against local `./data` while writing `--trials-log` and `--out-dir` strictly into disposable scratch space.
- `pm-report-verdict` confirms the persisted report JSON embeds `"gate_verdict":{"failures":[...],"status":"PASS"|"FAIL"}` matching stdout `<verdict>`.

## How to get to it (user POV)

- Run `pm_carry_batch --symbols <CSV> --from <YYYY-MM-DD> --to <YYYY-MM-DD> --data-dir <root> --prereg <file> --trials-log <file> --out-dir <dir> --entry-multiple-bps <bps> --exit-persistence <n> --min-hold-hours <h> --initial-usdt <int> --attempt <int>` in a terminal.

## Driving it with verify-parangsae.sh

Preconditions:

- `verify-parangsae.sh doctor` printed `DOCTOR_OK`.
- `SCRATCH="/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch"` is writable.
- For `pm-dev-run` and `pm-report-verdict`, `doctor` printed `local_data_dir=present` with `BTCUSDT`, `ETHUSDT`, and `SOLUSDT` data covering `2024-03-01..2024-03-31`.

- **Holdout refusal (`pm-holdout-lock`).** Pass `--to 2025-10-01` without `--unlock-holdout`. Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive pm-holdout-lock -- pm_carry_batch --symbols BTCUSDT,ETHUSDT,SOLUSDT --from 2025-09-01 --to 2025-10-01 --data-dir "${SCRATCH}/empty-data" --prereg research/prereg/2026-12-16-pm-multisymbol-carry.md --trials-log "${SCRATCH}/holdout-trials.jsonl" --out-dir "${SCRATCH}/holdout-out" --entry-multiple-bps 15000 --exit-persistence 3 --min-hold-hours 72 --initial-usdt 30000 --attempt 1` (expect non-zero exit). Exit code is non-zero, stderr reports holdout refusal, and `${SCRATCH}/holdout-out` contains no report JSON.
- **Isolated Dev run (`pm-dev-run`).** When `local_data_dir=present`, run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive pm-dev-mar24 -- pm_carry_batch --symbols BTCUSDT,ETHUSDT,SOLUSDT --from 2024-03-01 --to 2024-03-31 --data-dir ./data --prereg research/prereg/2026-12-16-pm-multisymbol-carry.md --trials-log "${SCRATCH}/dev-trials.jsonl" --out-dir "${SCRATCH}/dev-out" --entry-multiple-bps 15000 --exit-persistence 3 --min-hold-hours 72 --initial-usdt 30000 --attempt 1`. Exit code is `0` and stdout prints four space-separated fields `<run_id> <digest> <report_path> <verdict>`.
- **Second read-only report check (`pm-report-verdict`).** Inspect the written report and trial log. Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive pm-dev-inspect -- bash -c 'jq -e ".gate_verdict.status and .net_return_bps != null" "'"${SCRATCH}"'"/dev-out/*.json && wc -l "'"${SCRATCH}"'"/dev-trials.jsonl'`. Exit code is `0`, `gate_verdict.status` matches stdout `<verdict>`, and `dev-trials.jsonl` contains both `RunStarted` and `RunFinished` entries.

## Gotchas

- Never pass `--trials-log research/trials.jsonl` during verification. Doing so burns real preregistered DSR trial counts.
- Never pass `--unlock-holdout` during routine verification; Holdout (`2025-10-01..present`) is one-shot and human-gated.
- `pm_carry_batch` exits `0` even when `<verdict>` is `FAIL(...)`. Always inspect the fourth stdout token and `gate_verdict.status` in the JSON report.
- Windows spanning `2024-08-12` require `--mark-absence-csv docs/data/coverage-exclusions.csv`; otherwise `pm_carry_batch` aborts on the certified 2-minute Binance Vision `mark-price-kline` absence.
