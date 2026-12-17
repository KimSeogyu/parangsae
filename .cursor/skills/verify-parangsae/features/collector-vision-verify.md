# Binance Vision collector and verify

`parangsae-collect` downloads public `data.binance.vision` archives into a local Parquet store (`vision`) and verifies checksums, canonical payloads, and kline day-grid gaps locally (`verify`) without any API key or order route.

## Sub-features

- `collect-verify-local` verifies local Parquet partitions and checksums filtered by `--symbol`, `--dataset`, `--from`, and `--to`.
- `collect-verify-empty-dir` checks local verification against an empty disposable directory without touching `./data`.
- `collect-vision-live` downloads a bounded date range from `data.binance.vision` into a disposable directory using repeatable `--symbol` and `--monthly-only`.
- `collect-refuse-bad-dataset` refuses unknown dataset names with exit code `2` before writing any file.

## User entry points

- Run `parangsae-collect vision --dataset <name> --from <YYYY-MM-DD> --to <YYYY-MM-DD> [--symbol <SYM>]... [--monthly-only] [--data-dir <path>]`.
- Run `parangsae-collect verify [--data-dir <path>] [--dataset <name>]... [--symbol <SYM>]... [--from <YYYY-MM-DD>] [--to <YYYY-MM-DD>]`.

## Driving with verify-parangsae.sh

Confirm these preconditions before running commands:

- `verify-parangsae.sh doctor` printed `DOCTOR_OK`.
- `SCRATCH="/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch"` is writable.
- For `collect-verify-local`, `doctor` printed `local_data_dir=present`.
- For `collect-vision-live`, outbound HTTPS access to `data.binance.vision` is available.

Run the applicable recipes:

- **Invalid dataset refusal (`collect-refuse-bad-dataset`).** Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive collect-bad-ds -- parangsae-collect vision --dataset not-a-dataset --from 2024-09-01 --to 2024-09-01 --data-dir "${SCRATCH}/bad-data"`. Expect exit code `2`, stderr naming the invalid dataset, and zero Parquet files under `${SCRATCH}/bad-data`.
- **Read-only filtered local verify (`collect-verify-local`).** If `local_data_dir=present`, run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive collect-verify-local -- parangsae-collect verify --data-dir ./data --dataset funding-rate --symbol BTCUSDT --from 2024-03-01 --to 2024-03-31`. Expect exit code `0` and stdout reporting zero faults, zero conflicts, and zero unallowlisted gaps without modifying `./data`.
- **Bounded live ingest and verify (`collect-vision-live`).** If outbound HTTPS is allowed, run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive collect-vision-live -- parangsae-collect vision --dataset funding-rate --symbol BTCUSDT --from 2024-09-01 --to 2024-09-30 --monthly-only --data-dir "${SCRATCH}/vision-data"`, then run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive collect-verify-live -- parangsae-collect verify --data-dir "${SCRATCH}/vision-data" --symbol BTCUSDT --from 2024-09-01 --to 2024-09-30`. Expect exit code `0` for both commands and Parquet output inside `${SCRATCH}/vision-data/parquet/funding-rate/symbol=BTCUSDT/`.

## Gotchas

- `vision --symbol` defaults to `BTCUSDT`, whereas omitting `--symbol` on `verify` checks every symbol in `--data-dir`.
- `spot-kline` has no Vision folder alias, so pass `spot-kline` verbatim.
- `verify` exits `1` on checksum mismatches, conflicts, or unallowlisted gaps (such as the 2024-08-12 10:02 to 10:03 UTC Binance Vision `mark-price-kline` outage).
- Never pass `--data-dir ./data` to `parangsae-collect vision` during verification. Always target `${SCRATCH}`.
