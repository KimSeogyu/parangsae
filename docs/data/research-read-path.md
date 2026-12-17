# Research read path v0.4 for BTCUSDT USD-M (2026-10-23)

The completed 2026-10-24 H1 and H2 diagnostic used the separately accepted
[H1 and H2 reconstructed snapshot contract](h1-h2-reconstructed-snapshot.md).
The sections below document the wider v0.4 contract and its historical source
identities. Use the linked contract for that diagnostic's bounded inputs,
native clocks, and custody.

The research window starts on 2020-01-01. Dates before 2020-01-01 are out of
scope.

You can query the store through the DuckDB views in
`/workspace/reports/research-read-path.sql` (stored in this repository at
[research-read-path.sql](research-read-path.sql)):

```bash
duckdb -c ".read /workspace/reports/research-read-path.sql" \
	-c "select * from kline_1h limit 5"
```

Rust, Polars, and Arrow readers use the same Hive-partitioned Parquet globs.
The store is read-only for consumers.

## Layout

Each dataset stores one Parquet file per UTC day at
`/workspace/data/parangsae/parquet/<dataset>/symbol=BTCUSDT/date=YYYY-MM-DD/part.parquet`.

The v0.4 read path reads these locations:

- 1m klines read `um-kline`.
- Funding reads `/workspace/data/parangsae/runs/funding-4db8a75/parquet/funding-rate/...`
  from the fresh `main` commit `4db8a75` ingest. The old store copy matches on
  `rate` and `calc_time` across 7,395/7,395 rows.
- Other datasets exist in the store outside the v0 contract, namely
  `mark-price-kline`, `index-price-kline`, `premium-index-kline`, `spot-kline`,
  `metrics`, and `book-depth`.

## Units and point-in-time availability

Timestamps use UTC microseconds (`*_us`). Prices, volumes, and rates use
fixed-point ticks divided by `1e8` (`*_ticks / 1e8`).

The point-in-time key is `available_ts_us`. Never join on a value before its
`available_ts_us`.

- In 1m klines, `available_ts_us` equals `open_time + 60 s` on
  3,581,280/3,581,280 rows (measured). Derived 1h bars take the maximum over
  their 60 minutes, never before the hour ends.
- In the `funding` view, `available_ts_us` equals
  `greatest(stored, slot + 60 s)`. This expression produces the same result
  before and after unit C7. Rust readers must use the same expression.
- At v0.4 publication, `main` did not implement `available_ts_rules/v0.3`
  (unit C7). Stored `available_ts_us` equals `funding_time`, which is earlier
  than `event_ts` on 3,312/7,395 rows. The `funding` view applies `slot + 60 s`.
  Do not read the raw column until unit C7 lands.

## Coverage as of 2026-10-23 07:12 KST

| Dataset | Range | Days | Rows | Notes |
| --- | --- | --- | --- | --- |
| 1m klines | `2019-12-31..2026-10-21` | 2,487/2,487 | 3,581,280 (1,440/day on every day) | None |
| 1h klines (derived) | `2019-12-31..2026-10-21` | 2,487/2,487 | 59,688 (24/day) | 744/744 hours exact versus Vision 1h 2024-01 |
| Funding (8h) | `2020-01-01..2026-09-30` | 2,465/2,465 | 7,395 (3/day) | 2026-10 monthly archive not yet published |

Dates before 2020-01-01 are out of scope. October 2026 funding arrives with the
November monthly archive.

## Resolved conflicts (v0.3)

Both `kline_1m` and `kline_1h` read `um_1m_resolved`. All 105 real-value
`um-kline` conflicts are resolved, so no forced-flat window is needed.

- For 2023-11-10 15:06 to 16:45 UTC (100 min), the stored monthly rows are
  filler (99/100 rows have `count` 0). The daily archive (`sha` prefix
  `60fbc08c`) replaces them through
  `/workspace/data/parangsae/runs/resolutions/um-kline-2023-11-10.parquet`
  (`sha` prefix `d5f6bcd6`). The `aggTrades` check yields 79/100 exact matches
  and 100/100 within 0.50 USDT. Reviewer signed this resolution on 2026-10-22.
- For 2023-11-14 11:38 to 11:42 UTC (5 min), the stored monthly rows are
  correct (5/5 exact versus `aggTrades`), so no replacement applies.

## Mark price 1m (`mark_1m`, added in v0.2 for engine-v1)

The `mark_1m` view reads `parquet/mark-price-kline` from 2020-01-01 to
2026-10-21. It contains 3,579,785/3,579,840 minutes and is complete on
2,483/2,486 days. Availability is `open + 60 s` on every row.

The table below lists missing bar open times (UTC, inclusive) that are real
source gaps in `mark_1m_gaps`:

| First missing open | Last missing open | Minutes |
| --- | --- | ---: |
| 2020-01-19 13:09 | 2020-01-19 13:37 | 29 |
| 2020-12-17 07:32 | 2020-12-17 07:55 | 24 |
| 2024-08-12 10:02 | 2024-08-12 10:03 | 2 |

The `day_completeness` view reports minutes per day for `kline_1m` and
`mark_1m`.

## Premium index and index price 1m (added in v0.4 for H5)

The `premium_1m`, `index_1m`, and `premium_1d` views read
`parquet/premium-index-kline` and `parquet/index-price-kline`. Both datasets
come from checksum-verified Vision monthly archives over 2020-01-01 to
2026-10-21, with a grid of 3,579,840 minutes across 2,486 days.

- `premium_1m` has 3,579,639/3,579,840 minutes (201 missing across 11 gap
  records) and is complete on 2,478/2,486 days.
- `index_1m` has 3,579,780/3,579,840 minutes (60 missing across 4 gap records)
  and is complete on 2,482/2,486 days.
- Units use `*_ticks / 1e8`. The premium is a ratio, so 0.0009 equals 0.09%.
  Availability is `open + 60 s` on every row (0 exceptions in either view).
  The views omit source volume columns because they carry no meaning.
  `premium_1m.samples` is the source sample count, where 0 means no premium
  sample occurred in that minute and the bar is a flat carry-forward.
- `premium_1d` emits one row per UTC day for every day. Its price columns are
  `day_open_us`, `date`, `open`, `high`, `low`, `close` (the last present 1m
  close), and `mean_close` (the mean of present 1m closes). Its coverage
  columns are `minutes`, `complete` (1440/1440), `valid_minutes` (minutes with
  `samples > 0`), and `available_ts_us` (the maximum over members, which equals
  the next day at 00:00 UTC on complete days). Use a row only when
  `available_ts_us <= decision_ts`.
- Across 2020-12-18 to 2025-09-30 (2,517,120 minutes, 1,748 days),
  `premium_1m` has 2,517,054/2,517,120 minutes with 4 incomplete days
  (2022-07-12, 2022-07-13, 2023-11-10, and 2024-08-12). Over the same window,
  `index_1m` has 2,517,113/2,517,120 minutes with 2 incomplete days
  (2022-07-12 and 2024-08-12).
- Exactly 3,633 premium bars have all-zero prices (`OHLC = 0`). All occur in
  2020-01 to 2020-11, and none occur in 2020-12-18 to 2025-09-30. They appear
  in the Vision source as published (for example, 2020-01 has 7/7 matching rows
  in the raw CSV). Treat these bars as missing values, not as a premium of 0.
- `premium_1m` spans 824 schema-1 days (2020-01 to 2022-05 from headerless
  Vision CSVs, with 472 days in 2020-12-18 to 2025-09-30) and 1,662 schema-2
  days (from CSVs with a header). Each day uses one schema, so no days overlap.
  A fresh decimal re-parse checked the checksum-verified raw archives (30
  monthly and 5 daily, all checksums OK). It matched stored `open`, `high`,
  `low`, `close`, `count`, and `close_time` on 1,186,425/1,186,425 schema-1
  rows (824/824 days) and 128,160/128,160 schema-2 control rows (89 days).
- On 2023-08-29, 86 bars between 14:33 and 15:59 UTC have `samples = 0` and
  are flat, so `valid_minutes` is 1,354/1,440. Both the monthly archive and the
  daily Vision archive (checksums OK) contain these 86 bars, so this pattern
  comes from the source rather than a parse error. This day is the only day in
  2020-12-18 to 2025-09-30 with `valid_minutes < 1,380`.

## Holdout bound (v0.4)

Every row view (`kline_1m`, `kline_1h`, `funding`, `mark_1m`, `premium_1m`,
`index_1m`, and `premium_1d`) returns only rows with open or funding time
before 2025-10-01 00:00 UTC unless the session runs
`SET VARIABLE readpath_include_holdout = true;`. This view filter provides
defense in depth while the runner's partition guard remains the primary control.

Bounded row counts end at 2025-09-30 23:59 UTC (and 16:00 UTC for funding):

| View | Bounded rows |
| --- | ---: |
| `kline_1m` | 3,025,440 |
| `kline_1h` | 50,424 |
| `funding` | 6,300 |
| `mark_1m` | 3,023,945 |
| `premium_1m` | 3,023,799 |
| `index_1m` | 3,023,940 |
| `premium_1d` | 2,100 |

The metadata views (`day_completeness`, `mark_1m_gaps`, and `coverage_*`) are
unbounded and carry no market values.

## Coverage exclusions (v0.4)

The views `coverage_exclusions` and `coverage_excluded_days` and the file
[coverage-exclusions.csv](coverage-exclusions.csv) record real source absences.

- `coverage_exclusions` has one row per open real source gap in mark, index,
  and premium 1m. It holds 18 records (3 mark, 4 index, and 11 premium) with
  316 missing minutes. `kline_1m` has none.
- Columns are `dataset`, `view_name`, `date`, `first_missing_open_us`,
  `last_missing_open_us`, `missing_minutes`, and `source_status`. Missing bar
  opens are UTC and inclusive.
- Every row sets `source_status` to `known_source_absence`, because the bars
  are absent from the checksum-verified Vision monthly archive. The daily
  archive was checked only for mark 2024-08-12, where the bars are also absent.
- Gaps stay gaps. Nothing is filled or interpolated.
- `coverage_excluded_days` lists `(view_name, date)` for every UTC day touched
  by a gap. Totals are 3 days for mark, 4 days for index, and 8 days for
  premium.
- Within 2020-12-18 to 2025-09-30, exclusions cover 1 day for mark, 2 days for
  index, and 4 days for premium. A consumer must score an excluded day as
  excluded instead of aborting.
- [coverage-exclusions.csv](coverage-exclusions.csv) sits next to the SQL file
  and exports the same table for readers without DuckDB.

## Gaps

The gap resolution ledger lives at
`/workspace/data/parangsae/runs/gap-resolutions-2026-10-23.csv`. Gap records in
the store remain unmodified.

- Resolved records cover 127/127 `missing_file` records on 1m klines (10 um,
  54 mark, 59 index, and 4 premium). Each daily archive was missing, and the
  monthly archive supplies every slot.
- Open real source gaps total 26 `grid` records (3 mark, 4 index, 11
  premium, and 8 spot), with none in `um-kline`. Funding has 1 open record
  (`2026-10-01` `missing_file`) until the November archive arrives.

## Raw schemas

`um-kline` (`part.parquet`) has these columns:

```text
symbol, interval_us, open_time_us, close_time_us, open_ticks, high_ticks,
low_ticks, close_ticks, volume_ticks, quote_volume_ticks, count,
taker_buy_volume_ticks, taker_buy_quote_volume_ticks, event_ts_us,
available_ts_us, received_ts_us, schema_version, tick_domain, date
```

`funding-rate` (`part.parquet`) has these columns:

```text
symbol, raw_calc_time_us, funding_time_us, interval_hours, rate_ticks,
event_ts_us, available_ts_us, received_ts_us, schema_version, date
```
