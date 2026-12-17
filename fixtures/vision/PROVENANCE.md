# Vision fixtures

These small slices support the collector tests. They are not a market-data archive.

## File edits and digests

Each CSV file contains an unmodified line range from a public `data.binance.vision` object, except where the filename contains `bad`, `missing`, `off`, or `duplicate`. Only the cells under test are edited in those files.

- `um_kline_bad_taker_quote.csv` takes the first line of `um_kline_2021-06-01_headerless.csv` and sets `taker_buy_quote_volume` to `99999999.00000000`, which exceeds `quote_volume`. All other cells are unchanged.
- `um_kline_slice.zip` packs `um_kline_2021-06-01_headerless.csv` locally. It is not the original Vision zip, and its SHA-256 digest is not the Vision digest. The Vision digest observed for `BTCUSDT-1m-2021-06-01.zip` when cutting the slice was `fc949a2cdb72753faafbed1eb93a3a1847b3ba77056b6360a3a87e93a9f37141`.
- `listing_with_part.xml` uses the real daily kline key and size `67872` for `BTCUSDT-1m-2021-06-01.zip`. The `part-00000-example-c000.zip` key is synthetic so the filename allowlist has a name to quarantine.
- `book_gap_real_span.csv` keeps the real `2026-10-20 00:00:01` snapshot and moves a real later snapshot to `00:02:01` to create a 120-second span. Intermediate snapshots from that archive are omitted.

## Source objects

All source objects come from `https://data.binance.vision/`:

- `data/futures/um/daily/klines/BTCUSDT/1m/BTCUSDT-1m-2021-06-01.zip`
- `data/futures/um/daily/klines/BTCUSDT/1m/BTCUSDT-1m-2026-10-20.zip`
- `data/spot/daily/klines/BTCUSDT/1m/BTCUSDT-1m-2024-12-31.zip`
- `data/spot/daily/klines/BTCUSDT/1m/BTCUSDT-1m-2025-01-01.zip`
- `data/futures/um/monthly/fundingRate/BTCUSDT/BTCUSDT-fundingRate-2026-09.zip`
- `data/futures/um/daily/metrics/BTCUSDT/BTCUSDT-metrics-2026-10-20.zip`
- `data/futures/um/daily/metrics/BTCUSDT/BTCUSDT-metrics-2020-09-01.zip`
- `data/futures/um/daily/bookDepth/BTCUSDT/BTCUSDT-bookDepth-2026-10-20.zip`
- `data/futures/um/daily/bookDepth/BTCUSDT/BTCUSDT-bookDepth-2023-01-01.zip`
