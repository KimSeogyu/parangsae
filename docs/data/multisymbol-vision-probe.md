# Multi-symbol Binance Vision probe (PR-04)

`parangsae-collect` ingested and verified all five PM carry candidates
(`BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, and `XRPUSDT`) across all four
carry-critical datasets with 0 gaps, 0 conflicts, and 0 faults. `verify`
checked each symbol's partitions separately and found no BTCUSDT-only bug. Two
diagnostic gaps remained for Wave 2 at probe time (see
[Collector findings for Wave 2](#collector-findings-for-wave-2)).

This report records a 2-day smoke probe of the collector path. It is not source
admission for any symbol and does not certify the Dev window.

> **Post-probe status on `main` (`d757742`).** All three Wave 2 collector items
> recorded at commit `f9241f58` are now implemented. `crates/collector/src/run.rs`
> formats `{dataset}/{symbol}/{day}` in kline and funding verification faults.
> `crates/collector/src/bin/parangsae-collect.rs` accepts repeatable `--symbol`
> flags on both `vision` and `verify` (`vision` still defaults `--symbol` to
> `BTCUSDT` when omitted).

## Probe configuration and commands

The probe ran with these fixed parameters:

| Parameter | Value |
| --- | --- |
| Date | 2026-12-16 (UTC) against public `data.binance.vision` |
| Base commit | `f9241f586e8b10ec0741eb6d36e8f4f5decb1556` |
| Window | `2024-09-01` to `2024-09-02`, inclusive |
| Symbols | `BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, `XRPUSDT` |
| Datasets | `um-kline`, `spot-kline`, `mark-price-kline`, `funding-rate` |
| Data directory | `/tmp/parangsae-probe-5sym` (deleted after the probe) |

The probe executed these build, ingest, and verify commands:

```bash
sto-heavy -- cargo build -p parangsae-collector --bin parangsae-collect

for sym in BTCUSDT ETHUSDT SOLUSDT BNBUSDT XRPUSDT; do
	for ds in um-kline spot-kline mark-price-kline funding-rate; do
		target/debug/parangsae-collect vision --dataset "$ds" --symbol "$sym" \
			--from 2024-09-01 --to 2024-09-02 --data-dir /tmp/parangsae-probe-5sym
		echo "exit=$?"
	done
done

target/debug/parangsae-collect verify --data-dir /tmp/parangsae-probe-5sym
target/debug/parangsae-collect verify --data-dir /tmp/parangsae-probe-5sym \
	--dataset funding-rate --from 2024-09-01 --to 2024-09-02
```

`--jobs` and `--min-interval-ms` kept their defaults of 2 and 200. All 20
`vision` invocations finished in 8 min 33 s (measured wall clock).

## Observed ingest results

All 20 invocations exited with status 0. Every row reported
`allowlisted_gaps=0`, `quarantined=0`, and no `first_fault`.

| Symbol | Dataset | Exit | `rows_inserted` | `rows_unchanged` | Gaps | Conflicts | Faults | Archives |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `BTCUSDT` | `um-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `BTCUSDT` | `spot-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `BTCUSDT` | `mark-price-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `BTCUSDT` | `funding-rate` | 0 | 6 | 0 | 0 | 0 | 0 | 1 |
| `ETHUSDT` | `um-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `ETHUSDT` | `spot-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `ETHUSDT` | `mark-price-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `ETHUSDT` | `funding-rate` | 0 | 6 | 0 | 0 | 0 | 0 | 1 |
| `SOLUSDT` | `um-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `SOLUSDT` | `spot-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `SOLUSDT` | `mark-price-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `SOLUSDT` | `funding-rate` | 0 | 6 | 0 | 0 | 0 | 0 | 1 |
| `BNBUSDT` | `um-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `BNBUSDT` | `spot-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `BNBUSDT` | `mark-price-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `BNBUSDT` | `funding-rate` | 0 | 6 | 0 | 0 | 0 | 0 | 1 |
| `XRPUSDT` | `um-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `XRPUSDT` | `spot-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `XRPUSDT` | `mark-price-kline` | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| `XRPUSDT` | `funding-rate` | 0 | 6 | 0 | 0 | 0 | 0 | 1 |

The ingest counts confirm complete coverage for this 2-day window:

- Each kline dataset contains 2880 rows (2 days times 1440 minutes), so every
  minute is present. The 3 archives are the 2 daily files plus the `2024-09`
  monthly file. `rows_unchanged=2880` reflects the second archive covering the
  same keys with an equal payload (inferred from the archive count and the
  union rule in `crates/collector/src/run.rs`).
- Each funding dataset contains 6 rows (3 settlements per day). All five
  symbols used an 8-hour funding interval in this window (observed). One
  monthly archive supplied all 6 rows, because Vision publishes funding monthly
  only.

On disk, the collector wrote one Hive-style directory per symbol and day, such
as `parquet/um-kline/symbol=SOLUSDT/date=2024-09-02/part.parquet`. The five
symbols never shared a partition, and `crates/collector/src/store.rs` rejects a
partition that mixes symbols. Total disk size for raw zips and Parquet files
was 27 MB.

A second `vision --dataset funding-rate --symbol XRPUSDT` run over the same
window tested idempotency. It exited with status 0 and reported
`rows_inserted=0 rows_unchanged=6`.

## Observed verify results

Full verification exited with status 0:

```text
verify rows_inserted=0 rows_unchanged=0 gaps=0 allowlisted_gaps=0 conflicts=0 faults=0 quarantined=0 archives=50 datasets=all, days=all, archives=50/50 in scope
```

Fifty archives equal 5 symbols times `(3 + 3 + 3 + 1)`.

Filtered verification exited with status 0:

```text
verify rows_inserted=0 rows_unchanged=0 gaps=0 allowlisted_gaps=0 conflicts=0 faults=0 quarantined=0 archives=5 datasets=funding-rate, days=2024-09-01..2024-09-02, archives=5/50 in scope
```

Two planted faults ran on throwaway copies of the data directory to confirm
that the clean result is not vacuous for non-BTC symbols:

| Planted fault | Verify exit | Faults | `first_fault` |
| --- | ---: | ---: | --- |
| Delete `um-kline/symbol=SOLUSDT/date=2024-09-02/part.parquet` | 1 | 2880 | `missing parquet row 1725235200000000` |
| Overwrite `um-kline/symbol=ETHUSDT/date=2024-09-01/part.parquet` with the `BTCUSDT` file for the same day | 1 | 2880 | `conflict 1725148800000000` |

`verify` caught both planted faults. The second plant proved that `verify`
compares `ETHUSDT` rows against `ETHUSDT` archives and rejects `BTCUSDT`
payloads. Timestamp `1725235200000000` is `2024-09-02T00:00:00Z`, and
`1725148800000000` is `2024-09-01T00:00:00Z`.

## Collector findings for Wave 2

### Observed at commit `f9241f58`

1. Kline and funding faults did not name the partition. In
   `crates/collector/src/run.rs` at commit `f9241f58`, lines 1627 and 1631
   (klines) and lines 1713 and 1716 (funding) formatted only the timestamp.
   Lines 1246 and 1250 on the stored-facts path already formatted
   `dataset/symbol/day`. With five symbols, `first_fault` could not name which
   symbol failed. The fix adds the `dataset/symbol/day` prefix to those four
   messages.
2. `verify` lacked a symbol filter. `VerifyArgs`
   (`crates/collector/src/bin/parangsae-collect.rs`, lines 50 to 63 at commit
   `f9241f58`) and `VerifyFilter` accepted only datasets and days. Verifying
   one symbol re-read every symbol's archives, so verify cost grew with the
   universe.
3. `vision` took one symbol per invocation
   (`crates/collector/src/bin/parangsae-collect.rs`, lines 42 to 43 at commit
   `f9241f58`, default `BTCUSDT`, and `RunRequest.symbol` at line 33 of
   `crates/collector/src/run.rs`). Five symbols needed five runs per dataset,
   and an omitted `--symbol` silently backfilled `BTCUSDT`.

### Inferred

4. Each kline fault counts once per archive that covers the row. One deleted
   1440-row partition produced 2880 faults because both the daily archive and
   the monthly archive covered it. Fault counts measure archive comparisons,
   not unique rows.
5. Remaining `BTCUSDT` literals in `crates/collector/src` live only in tests
   and the CLI default (`grep`, observed). Nothing in the ingest or verify path
   branches on the symbol name.

### Unknown

- Whether all five symbols have full Vision coverage from 2020-12-18 across all
  four datasets. This probe read 2 days in 2024, so the M1-2 backfill must
  answer this question.
- Whether any of the five symbols changed funding intervals away from 8 hours
  inside the Dev window.
