# Binance Vision collector and verify

The collector downloads public `data.binance.vision` archives into a local Parquet store (`vision`) and re-verifies checksums, canonical payloads, and kline day-grid gaps locally (`verify`) without any API key or order route.

## Sub-features

- `collect-verify-local` verifies local Parquet partitions and checksums filtered by `--symbol`, `--dataset`, `--from`, and `--to`.
- `collect-verify-empty-dir` checks local verification behavior against an empty disposable directory without touching `./data`.
- `collect-vision-live` downloads a bounded date range from `data.binance.vision` into a disposable data directory (supports repeatable `--symbol` and `--monthly-only`).
- `collect-refuse-bad-dataset` refuses unknown dataset names with exit code `2` before writing any file.

## How to get to it (user POV)

- Run `parangsae-collect vision --dataset <name> --from <YYYY-MM-DD> --to <YYYY-MM-DD> [--symbol <SYM>]... [--monthly-only] [--data-dir <path>]` in a terminal.
- Run `parangsae-collect verify [--data-dir <path>] [--dataset <name>]... [--symbol <SYM>]... [--from <YYYY-MM-DD>] [--to <YYYY-MM-DD>]` in a terminal.

## Driving it with verify-parangsae.sh

Preconditions:

- `verify-parangsae.sh doctor` printed `DOCTOR_OK`.
- `SCRATCH="/tmp/parangsae-verify-${PARANGSAE_VERIFY_RUN_ID}/scratch"` is writable.
- For `collect-verify-local`, `doctor` printed `local_data_dir=present`. For `collect-vision-live`, outbound HTTPS access to `data.binance.vision` is available.

- **Invalid dataset refusal (`collect-refuse-bad-dataset`).** Run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive collect-bad-ds -- parangsae-collect vision --dataset not-a-dataset --from 2024-09-01 --to 2024-09-01 --data-dir "${SCRATCH}/bad-data"` (expect non-zero exit). Exit code is `2`, stderr names the invalid dataset, and `${SCRATCH}/bad-data` contains no Parquet files.
- **Read-only filtered local verify (`collect-verify-local`).** When `local_data_dir=present`, run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive collect-verify-local -- parangsae-collect verify --data-dir ./data --dataset funding-rate --symbol BTCUSDT --from 2024-03-01 --to 2024-03-31`. Exit code is `0` and stdout reports zero faults, zero conflicts, and zero unallowlisted gaps without modifying `./data`.
- **Bounded live ingest and verify (`collect-vision-live`).** When network access is allowed, run `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive collect-vision-live -- parangsae-collect vision --dataset funding-rate --symbol BTCUSDT --from 2024-09-01 --to 2024-09-30 --monthly-only --data-dir "${SCRATCH}/vision-data"`, then confirm persisted artifacts with `.cursor/skills/verify-parangsae/scripts/verify-parangsae.sh drive collect-verify-live -- parangsae-collect verify --data-dir "${SCRATCH}/vision-data" --symbol BTCUSDT --from 2024-09-01 --to 2024-09-30`. Both commands exit `0` and `${SCRATCH}/vision-data/parquet/funding-rate/symbol=BTCUSDT/` contains Parquet output.

## Gotchas

- `vision --symbol` defaults to `BTCUSDT`, while omitting `--symbol` on `verify` checks every symbol present in `--data-dir`.
- `spot-kline` has no Vision folder alias; always spell it `spot-kline`.
- `verify` exits `1` on checksum mismatches, conflicts, or unallowlisted gaps (for example the 2024-08-12 10:02 to 10:03 UTC Binance Vision `mark-price-kline` outage).
- Never pass `--data-dir ./data` to `parangsae-collect vision` during verification; always target `${SCRATCH}`.
