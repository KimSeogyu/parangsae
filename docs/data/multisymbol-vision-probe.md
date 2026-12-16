# Multi-symbol Binance Vision probe (PR-04)

Result: `parangsae-collect` ingests and verifies all five PM carry candidates
(`BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, `XRPUSDT`) for the four
carry-critical datasets with zero gaps, conflicts, and faults. `verify` checks
each symbol's partitions separately. No BTCUSDT-only bug was found. Two
diagnostic gaps remain for Wave 2 (section 4).

This is a 2-day smoke probe of the collector path. It is not source admission
for any symbol and does not certify the Dev window.

## 1. What was run

- Date: 2026-12-16 (UTC), against public `data.binance.vision`.
- Base: `f9241f586e8b10ec0741eb6d36e8f4f5decb1556`.
- Window: `2024-09-01` to `2024-09-02`, inclusive.
- Symbols: `BTCUSDT`, `ETHUSDT`, `SOLUSDT`, `BNBUSDT`, `XRPUSDT`.
- Datasets: `um-kline`, `spot-kline`, `mark-price-kline`, `funding-rate`.
- Data dir: `/tmp/parangsae-probe-5sym`, deleted after the probe.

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

`--jobs` and `--min-interval-ms` used their defaults (2 and 200). The 20
`vision` invocations took 8 min 33 s in total (measured wall clock).

## 2. Observed ingest results

Every one of the 20 invocations exited 0. All 20 rows have
`allowlisted_gaps=0`, `quarantined=0`, and no `first_fault`.

| Symbol | Dataset | Exit | rows_inserted | rows_unchanged | gaps | conflicts | faults | archives |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| BTCUSDT | um-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| BTCUSDT | spot-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| BTCUSDT | mark-price-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| BTCUSDT | funding-rate | 0 | 6 | 0 | 0 | 0 | 0 | 1 |
| ETHUSDT | um-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| ETHUSDT | spot-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| ETHUSDT | mark-price-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| ETHUSDT | funding-rate | 0 | 6 | 0 | 0 | 0 | 0 | 1 |
| SOLUSDT | um-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| SOLUSDT | spot-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| SOLUSDT | mark-price-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| SOLUSDT | funding-rate | 0 | 6 | 0 | 0 | 0 | 0 | 1 |
| BNBUSDT | um-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| BNBUSDT | spot-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| BNBUSDT | mark-price-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| BNBUSDT | funding-rate | 0 | 6 | 0 | 0 | 0 | 0 | 1 |
| XRPUSDT | um-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| XRPUSDT | spot-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| XRPUSDT | mark-price-kline | 0 | 2880 | 2880 | 0 | 0 | 0 | 3 |
| XRPUSDT | funding-rate | 0 | 6 | 0 | 0 | 0 | 0 | 1 |

Reading the table:

- Klines: 2880 rows is 2 days times 1440 minutes, so every minute is present.
  Three archives are the two daily files plus the `2024-09` monthly file.
  `rows_unchanged=2880` is the second archive covering the same keys with an
  equal payload (inferred from the archive count and the run.rs union rule).
- Funding: 6 rows is three settlements per day for each symbol. All five
  symbols were on an 8-hour funding interval in this window (observed). One
  monthly archive supplies them, and Vision publishes funding monthly only.

Layout on disk: one Hive-style directory per symbol and day, for example
`parquet/um-kline/symbol=SOLUSDT/date=2024-09-02/part.parquet`. The five
symbols never share a partition, and `store.rs` rejects a partition that mixes
symbols. Total size for the probe was 27 MB (raw zips plus parquet).

Idempotency: a second `vision --dataset funding-rate --symbol XRPUSDT` run over
the same window exited 0 with `rows_inserted=0 rows_unchanged=6`.

## 3. Observed verify results

Full verify, exit 0:

```text
verify rows_inserted=0 rows_unchanged=0 gaps=0 allowlisted_gaps=0 conflicts=0 faults=0 quarantined=0 archives=50 datasets=all, days=all, archives=50/50 in scope
```

Fifty archives is 5 symbols times (3 + 3 + 3 + 1). Filtered verify, exit 0:

```text
verify rows_inserted=0 rows_unchanged=0 gaps=0 allowlisted_gaps=0 conflicts=0 faults=0 quarantined=0 archives=5 datasets=funding-rate, days=2024-09-01..2024-09-02, archives=5/50 in scope
```

Planted faults, each on a throwaway copy of the data dir, to show the clean
result is not vacuous for non-BTC symbols:

| Plant | verify exit | faults | first_fault |
| --- | ---: | ---: | --- |
| Delete `um-kline/symbol=SOLUSDT/date=2024-09-02/part.parquet` | 1 | 2880 | `missing parquet row 1725235200000000` |
| Overwrite `um-kline/symbol=ETHUSDT/date=2024-09-01/part.parquet` with the BTCUSDT file for the same day | 1 | 2880 | `conflict 1725148800000000` |

Both plants are caught. The second one shows `verify` compares ETHUSDT rows
against ETHUSDT archives and does not accept BTCUSDT payloads in their place.
`1725235200000000` is 2024-09-02T00:00:00Z and `1725148800000000` is
2024-09-01T00:00:00Z.

## 4. Collector findings for Wave 2

Observed:

1. Kline and funding faults do not name the partition. `run.rs:1627` and
   `run.rs:1631` (klines) and `run.rs:1713` and `run.rs:1716` (funding) format
   only the timestamp. The stored-facts path at `run.rs:1246` and
   `run.rs:1250` already formats `dataset/symbol/day`. With five symbols, the
   `first_fault` text above cannot say which symbol failed. Fix: use the same
   `dataset/symbol/day` prefix in those four messages.
2. `verify` has no symbol filter. `VerifyArgs` (`parangsae-collect.rs:50-63`)
   and `VerifyFilter` take only datasets and days. Verifying one symbol
   re-reads every symbol's archives, so verify cost grows with the universe.
3. `vision` takes one symbol per invocation (`parangsae-collect.rs:42-43`,
   default `BTCUSDT`; `RunRequest.symbol` at `run.rs:33`). Five symbols need
   five runs per dataset. This works, but a forgotten `--symbol` silently
   backfills BTCUSDT.

Inferred:

4. A kline fault counts once per archive that covers the row. One deleted
   1440-row partition produced 2880 faults, because the daily and monthly
   archives both cover it. Counts are archive comparisons, not unique rows.
5. The BTCUSDT literals left in `crates/collector/src` are in tests and the
   CLI default only (`grep`, observed). Nothing in the ingest or verify path
   branches on the symbol name.

Unknown:

- Whether every symbol has full Vision coverage from 2020-12-18 for all four
  datasets. This probe read 2 days in 2024. The M1-2 backfill must answer it.
- Funding-interval changes away from 8 hours for any of the five symbols
  inside the Dev window.
