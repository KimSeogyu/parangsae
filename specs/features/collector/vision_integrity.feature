Feature: Vision archive integrity
  A Vision row is stored only after the declared clock, the schema, and the
  dataset checks accept it. The same key with the same payload is a no-op.
  The same key with a different payload does not replace the stored row.

  Scenario: a headerless USD-M minute passes close time, OHLC, and taker buy
    Given the kline fixture "um_kline_2021-06-01_headerless.csv" as USD-M milliseconds
    When the kline rows are checked
    Then there is no row fault

  Scenario: a close time that is not open plus the interval minus one millisecond fails
    Given the kline fixture "um_kline_bad_close.csv" as USD-M milliseconds
    When the kline rows are checked
    Then the first fault is "close_time"

  Scenario: a low above the open fails OHLC
    Given the kline fixture "um_kline_bad_ohlc.csv" as USD-M milliseconds
    When the kline rows are checked
    Then the first fault is "ohlc"

  Scenario: taker buy above volume fails
    Given the kline fixture "um_kline_bad_taker.csv" as USD-M milliseconds
    When the kline rows are checked
    Then the first fault is "taker_buy"

  Scenario: spot milliseconds on 2024-12-31 pass the close-time rule
    Given the kline fixture "spot_kline_2024-12-31_ms.csv" as spot on 2024-12-31
    When the kline rows are checked
    Then there is no row fault

  Scenario: spot microseconds on 2025-01-01 pass the declared one-microsecond close tick
    Given the kline fixture "spot_kline_2025-01-01_us.csv" as spot on 2025-01-01
    When the kline rows are checked
    Then there is no row fault

  Scenario: the 2025-01-01 spot close fails when the close tick is declared as one millisecond
    Given the kline fixture "spot_kline_2025-01-01_us.csv" as spot on 2025-01-01
    When the kline rows are checked as a one-millisecond close tick
    Then the first fault is "close_time"

  Scenario: the 2024-12-31 spot close fails when the close tick is declared as one microsecond
    Given the kline fixture "spot_kline_2024-12-31_ms.csv" as spot on 2024-12-31
    When the kline rows are checked as a one-microsecond close tick
    Then the first fault is "close_time"

  Scenario: a microsecond spot file read as milliseconds fails the declared unit
    Given the kline fixture "spot_kline_2025-01-01_us.csv" as USD-M milliseconds
    Then parsing fails the "timestamp_unit" check

  Scenario: a millisecond spot file read as microseconds fails the declared unit
    Given the kline fixture "spot_kline_2024-12-31_ms.csv" as spot microseconds
    Then parsing fails the "timestamp_unit" check

  Scenario: taker buy quote above quote volume fails
    Given the kline fixture "um_kline_bad_taker_quote.csv" as USD-M milliseconds
    When the kline rows are checked
    Then the first fault is "taker_buy_quote"

  Scenario: a part file name is quarantined and a daily kline name is an archive
    Given the listing fixture "listing_with_part.xml"
    When the names are classified for um-kline BTCUSDT
    Then "part-00000-example-c000.zip" is quarantined
    And "BTCUSDT-1m-2021-06-01.zip" is an archive

  Scenario: a checksum mismatch fails
    Given the zip fixture "um_kline_slice.zip" and checksum "um_kline_slice.zip.CHECKSUM.bad"
    Then the checksum check fails

  Scenario: the slice zip matches its checksum
    Given the zip fixture "um_kline_slice.zip" and checksum "um_kline_slice.zip.CHECKSUM"
    Then the checksum matches

  Scenario: a funding calc_time a few milliseconds late snaps and keeps the raw time
    Given the funding fixture "funding_2026-09-01.csv"
    Then the first funding raw time is 1788220800005000 microseconds
    And the first funding slot is 1788220800000000 microseconds

  Scenario: a funding calc_time an hour off the slot fails
    Given the funding fixture "funding_off_slot.csv"
    Then parsing fails the "funding_snap" check

  Scenario: a missing 08:00 settlement is a funding gap
    Given the funding fixture "funding_missing_slot.csv"
    When the September 2026 funding slots are checked
    Then a funding gap covers 1788220800000000 plus 8 hours

  Scenario: January 2020 funding rates in scientific notation are exact ticks and the month has no gap
    Given the funding fixture "BTCUSDT-fundingRate-2020-01.csv"
    Then the funding row at calc_time 1577836800000 has -35 rate ticks
    And the funding row at calc_time 1577865600000 has -1 rate ticks
    And the funding row at calc_time 1577894400000 has -10 rate ticks
    And the funding row at calc_time 1577923200000 has 6 rate ticks
    And the funding row at calc_time 1577952000000 has 0 rate ticks
    And the funding row at calc_time 1578124800000 has 84 rate ticks
    And January 2020 has no funding_slot gap

  Scenario: metrics are ordered by create_time and the publication lag is unverified
    Given the metrics fixture "metrics_2026-10-20_unsorted.csv"
    When the metrics rows are ordered
    Then the metrics rows increase by create_time
    And the metrics publication lag is unverified
    And available_ts is create_time plus 5 minutes

  Scenario: identical metrics rows collapse to one slot
    Given the metrics fixture "metrics_2020-09-01_duplicate.csv"
    When the metrics rows are ordered
    Then the metrics row count is 1

  Scenario: bookDepth accepts a complete 10-level set and a complete 12-level set
    Given the book fixture "book_2023-01-01_one_ts.csv"
    When the book rows are checked
    Then there is no row fault
    And the book level schema is 1
    Given the book fixture "book_2026-10-20_one_ts.csv"
    When the book rows are checked
    Then there is no row fault
    And the book level schema is 2

  Scenario: a timestamp that is neither level set fails
    Given the book fixture "book_bad_levels.csv"
    When the book rows are checked
    Then the first fault is "level_set"

  Scenario: book depth that is not cumulative fails
    Given the book fixture "book_bad_monotonic.csv"
    When the book rows are checked
    Then the first fault is "monotonic"

  Scenario: book notional outside the implied-price band fails
    Given the book fixture "book_bad_notional.csv"
    When the book rows are checked
    Then a fault is "notional"

  Scenario: a book span longer than 90 seconds is a gap
    Given the book fixture "book_gap_real_span.csv"
    When the book gaps on 2026-10-20 are checked
    Then a book gap is longer than 90 seconds

  Scenario: an allowlisted missing book day is not a command failure
    When coverage for missing book day 2023-02-08 is judged
    Then the gap does not fail the command
    When coverage for missing book day 2026-09-01 is judged
    Then the gap fails the command

  Scenario: a complete 1m day has no gap and removing one bar records one
    Given a complete BTCUSDT 1m day on 2026-09-01
    Then that day has no kline gap
    When the last bar is removed
    Then that day has a kline gap

  Scenario: the same kline payload is unchanged and a different open is a conflict
    Given a stored BTCUSDT kline in a fresh data directory
    When the same kline is written again
    Then the write counts as unchanged
    When the same normalized kline from a headed CSV is written
    Then the write counts as unchanged
    And the stored kline keeps its headerless source schema
    When a different open is written for that key
    Then the write counts as a conflict
    And the stored open is unchanged

  Scenario: one refused generated-owned fact keeps the complete partition unchanged
    Given a generated-owned kline partition in a fresh data directory
    When a partition trial contains a new key, two conflicts, and an equal row
    Then the partition trial reports zero inserts, one unchanged row, and two conflicts
    And the complete original kline and Parquet bytes remain unchanged
    And both rejected payloads are recorded against the first stored row

  Scenario: loaded baseline and incoming rows must belong to the same symbol group
    Given a BTCUSDT partition containing a copied ETHUSDT baseline row
    When a BTCUSDT new key is offered to that partition
    Then the partition trial fails with fact_authority
    And the complete original kline and Parquet bytes remain unchanged
    And no new key or conflict log is created

  Scenario: TradFi ex-dividend funding transitions ingest, verify, replay idempotently, and reject tampered special dividends
    Given a fresh data directory with a September 2026 GOOGLUSDT funding archive containing an ex-dividend 1h transition and SpecialDividend row
    When the GOOGLUSDT funding archive is verified
    Then verify reports no faults
    And the stored 2026-09-04 funding rows include both the regular 00:00:00 and SpecialDividend 00:00:01 settlements
    When the identical GOOGLUSDT funding archive is ingested again
    Then the re-ingest inserts 0 rows and leaves 95 rows unchanged with 0 conflicts
    When a GOOGLUSDT funding archive with a tampered SpecialDividend rate is ingested
    Then the tampered SpecialDividend ingest reports 1 conflict and leaves the stored SpecialDividend rate unchanged

  Scenario: an unsupported funding interval of 4 hours is rejected
    When a funding CSV with funding_interval_hours 4 is parsed
    Then parsing fails the "funding_interval" check
