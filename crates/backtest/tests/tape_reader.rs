//! Tape reader. Committed fixtures stay tiny; rejects are written to a tempdir.

#[path = "common/parquet_fix.rs"]
mod parquet_fix;

use std::fs;
use std::path::{Path, PathBuf};

use parangsae_backtest::{funding_available, Overlay, Tape, TapeConfig, TapeError, UtcDate};
use parangsae_core::{Symbol, UtcMicros};
use parquet_fix::{
    write_day, write_overlay, write_overlay_row, write_premium, Day, OverlayRow, DAY, SYMBOL,
};
use sha2::{Digest, Sha256};

fn symbol() -> Symbol {
    Symbol::new(SYMBOL).unwrap()
}

fn load_cfg(root: &std::path::Path) -> TapeConfig {
    TapeConfig {
        holdout_start: UtcDate::parse("2025-10-01").unwrap().start_us(),
        overlays: Vec::new(),
        funding_root: root.to_path_buf(),
        include_premium: false,
    }
}

fn day() -> UtcDate {
    UtcDate::parse(DAY).unwrap()
}

fn assert_three_bars(tape: &Tape) {
    let start = day().start_us().micros();
    assert_eq!(tape.bars.len(), 3);
    assert_eq!(tape.marks.len(), 3);
    assert_eq!(tape.funding.len(), 1);
    assert_eq!(tape.bars[0].open_time.micros(), start);
    assert_eq!(tape.bars[0].open.ticks(), 100 * 100_000_000);
    assert_eq!(tape.bars[1].close.ticks(), 101 * 100_000_000);
    assert_eq!(tape.bars[2].close.ticks(), 102 * 100_000_000);
    assert_eq!(tape.bars[0].close_time.micros(), start + 60_000_000 - 1_000);
    assert_eq!(
        tape.bars[0].available.micros(),
        tape.bars[0].close_time.micros() + 1_000
    );
    assert_eq!(tape.marks[0].close.ticks(), 200 * 100_000_000);
    assert_eq!(tape.marks[2].close.ticks(), 202 * 100_000_000);
    assert_eq!(tape.funding[0].funding_time.micros(), start);
    assert_eq!(tape.funding[0].rate.ticks(), 7697);
    assert_eq!(tape.funding[0].interval_hours, 8);
    assert_eq!(tape.funding[0].available.micros(), start + 60_000_000);
    assert_eq!(tape.bars[0].count, 1);
}

#[test]
fn committed_fixture_loads_three_bars() {
    let root = PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../../fixtures/backtest");
    let tape = Tape::load(&root, &symbol(), day(), day(), &load_cfg(&root)).unwrap();
    assert_three_bars(&tape);
}

#[test]
fn tempdir_fixture_round_trips() {
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    let tape = Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap();
    assert_three_bars(&tape);
    assert!(tape.premium.is_empty());
}

#[test]
fn premium_index_keeps_a_negative_close_and_a_zero_count() {
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    write_premium(dir.path(), &[-50_000_000, 0], &[1, 0]).unwrap();
    let mut cfg = load_cfg(dir.path());
    cfg.include_premium = true;
    let tape = Tape::load(dir.path(), &symbol(), day(), day(), &cfg).unwrap();
    assert_eq!(tape.premium.len(), 2);
    assert_eq!(tape.premium[0].close_ticks, -50_000_000);
    assert_eq!(tape.premium[0].count, 1);
    assert_eq!(
        tape.premium[0].available.micros(),
        tape.premium[0].open_time.micros() + 60_000_000
    );
    assert_eq!(tape.premium[1].close_ticks, 0);
    assert_eq!(tape.premium[1].count, 0);
}

#[test]
fn reversed_range_is_rejected() {
    let dir = tempfile::tempdir().unwrap();
    let err = Tape::load(
        dir.path(),
        &symbol(),
        day().next(),
        day(),
        &load_cfg(dir.path()),
    )
    .unwrap_err();
    assert_eq!(err, TapeError::Range);
}

#[test]
fn missing_day_is_rejected() {
    let dir = tempfile::tempdir().unwrap();
    let err = Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap_err();
    assert!(matches!(err, TapeError::MissingFile { .. }));
}

#[test]
fn bad_interval_schema_scale_symbol_and_price_are_rejected() {
    let cases = [
        (
            Day {
                interval_us: 1,
                ..Day::good()
            },
            "interval",
        ),
        (
            Day {
                schema_version: 9,
                ..Day::good()
            },
            "schema",
        ),
        (
            Day {
                scale: "1",
                ..Day::good()
            },
            "scale",
        ),
        (
            Day {
                row_symbol: "ETHUSDT",
                ..Day::good()
            },
            "symbol",
        ),
        (
            Day {
                close_sign: -1,
                ..Day::good()
            },
            "price",
        ),
        (
            Day {
                null_open: true,
                ..Day::good()
            },
            "null",
        ),
        (
            Day {
                omit_open: true,
                ..Day::good()
            },
            "column",
        ),
        (
            Day {
                funding_schema: 1,
                ..Day::good()
            },
            "funding-schema",
        ),
    ];
    for (day_spec, label) in cases {
        let dir = tempfile::tempdir().unwrap();
        write_day(dir.path(), &day_spec).unwrap();
        let err =
            Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap_err();
        match label {
            "interval" => assert!(matches!(err, TapeError::Interval { .. }), "{err:?}"),
            "schema" => assert!(matches!(err, TapeError::UnknownSchema { .. }), "{err:?}"),
            "scale" => assert!(matches!(err, TapeError::Scale { .. }), "{err:?}"),
            "symbol" => assert!(matches!(err, TapeError::SymbolMismatch { .. }), "{err:?}"),
            "price" => assert!(matches!(err, TapeError::BadPrice { .. }), "{err:?}"),
            "null" => assert!(matches!(err, TapeError::NullColumn { .. }), "{err:?}"),
            "column" => assert!(matches!(err, TapeError::MissingColumn { .. }), "{err:?}"),
            "funding-schema" => {
                assert!(
                    matches!(err, TapeError::UnknownSchema { got: 1, .. }),
                    "{err:?}"
                )
            }
            _ => panic!("label {label}"),
        }
    }
}

#[test]
fn t6_funding_available_uses_the_later_of_stored_and_slot_plus_60s() {
    let slot = 1_700_000_000_000_000i64;
    let lag = 60_000_000;
    assert_eq!(funding_available(slot, slot, slot).unwrap(), slot + lag);
    assert_eq!(
        funding_available(slot + lag, slot, slot).unwrap(),
        slot + lag
    );
    assert_eq!(
        funding_available(slot + lag + 5, slot, slot).unwrap(),
        slot + lag + 5
    );
    let err = funding_available(slot, slot, slot + lag + 1).unwrap_err();
    assert!(matches!(
        err,
        TapeError::FundingBeforeEvent {
            funding_time
        } if funding_time == UtcMicros::from_micros(slot)
    ));
}

#[test]
fn t6_parquet_applies_the_max_rule_once() {
    let stored = Day {
        funding_available_delta: 0,
        funding_event_delta: 0,
        ..Day::good()
    };
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &stored).unwrap();
    let tape = Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap();
    let start = day().start_us().micros();
    assert_eq!(tape.funding[0].available.micros(), start + 60_000_000);

    let lagged = Day {
        funding_available_delta: 60_000_000,
        funding_event_delta: 0,
        ..Day::good()
    };
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &lagged).unwrap();
    let tape = Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap();
    assert_eq!(tape.funding[0].available.micros(), start + 60_000_000);

    let early = Day {
        funding_available_delta: 0,
        funding_event_delta: 60_000_000 + 1,
        ..Day::good()
    };
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &early).unwrap();
    let err = Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap_err();
    assert!(
        matches!(err, TapeError::FundingBeforeEvent { .. }),
        "{err:?}"
    );
}

#[test]
fn schema_1_klines_match_schema_2_bars() {
    let mut schema_1 = Day::good();
    schema_1.schema_version = 1;
    let left = tempfile::tempdir().unwrap();
    let right = tempfile::tempdir().unwrap();
    write_day(left.path(), &schema_1).unwrap();
    write_day(right.path(), &Day::good()).unwrap();
    let a = Tape::load(left.path(), &symbol(), day(), day(), &load_cfg(left.path())).unwrap();
    let b = Tape::load(
        right.path(),
        &symbol(),
        day(),
        day(),
        &load_cfg(right.path()),
    )
    .unwrap();
    assert_eq!(a.bars, b.bars);
    assert_eq!(a.marks, b.marks);
    assert_eq!(a.funding, b.funding);
}

#[test]
fn before_sample_date_is_refused_before_the_poison_file_is_read() {
    let dir = tempfile::tempdir().unwrap();
    for dataset in ["um-kline", "mark-price-kline", "funding-rate"] {
        poison(dir.path(), dataset, "2020-12-17");
    }
    let day = UtcDate::parse("2020-12-17").unwrap();
    let err = Tape::load(dir.path(), &symbol(), day, day, &load_cfg(dir.path())).unwrap_err();
    assert_eq!(err, TapeError::BeforeSampleRequested);

    let both = tempfile::tempdir().unwrap();
    for date in ["2020-12-17", "2020-12-18"] {
        for dataset in ["um-kline", "mark-price-kline", "funding-rate"] {
            poison(both.path(), dataset, date);
        }
    }
    let start = UtcDate::parse("2020-12-17").unwrap();
    let end = UtcDate::parse("2020-12-18").unwrap();
    let err = Tape::load(both.path(), &symbol(), start, end, &load_cfg(both.path())).unwrap_err();
    assert_eq!(err, TapeError::BeforeSampleRequested);
}

#[test]
fn load_refuses_a_holdout_or_pre_sample_row_inside_an_in_sample_file() {
    let holdout = UtcDate::parse("2025-10-01").unwrap().start_us().micros();
    let before = UtcDate::parse("2020-12-17").unwrap().start_us().micros();
    let start = day().start_us().micros();
    let grid = |shifted: i64| vec![start, start + 60_000_000, shifted];

    let mut um = Day::good();
    um.um_open_us = Some(grid(holdout));
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &um).unwrap();
    let err = Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap_err();
    assert_eq!(
        err,
        TapeError::HoldoutRow {
            at: UtcMicros::from_micros(holdout)
        }
    );

    let mut mark = Day::good();
    mark.mark_open_us = Some(grid(before));
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &mark).unwrap();
    let err = Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap_err();
    assert_eq!(
        err,
        TapeError::BeforeSample {
            at: UtcMicros::from_micros(before)
        }
    );

    let mut funding = Day::good();
    funding.funding_time_us = Some(holdout);
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &funding).unwrap();
    let err = Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap_err();
    assert_eq!(
        err,
        TapeError::HoldoutRow {
            at: UtcMicros::from_micros(holdout)
        }
    );
}

#[test]
fn h1_holdout_date_is_refused_before_the_poison_file_is_read() {
    let dir = tempfile::tempdir().unwrap();
    poison(dir.path(), "um-kline", "2025-10-01");
    poison(dir.path(), "mark-price-kline", "2025-10-01");
    poison(dir.path(), "funding-rate", "2025-10-01");
    let day = UtcDate::parse("2025-10-01").unwrap();
    let err = Tape::load(dir.path(), &symbol(), day, day, &load_cfg(dir.path())).unwrap_err();
    assert_eq!(err, TapeError::HoldoutRequested);

    let both = tempfile::tempdir().unwrap();
    for date in ["2025-09-30", "2025-10-01"] {
        poison(both.path(), "um-kline", date);
        poison(both.path(), "mark-price-kline", date);
        poison(both.path(), "funding-rate", date);
    }
    let start = UtcDate::parse("2025-09-30").unwrap();
    let end = UtcDate::parse("2025-10-01").unwrap();
    let err = Tape::load(both.path(), &symbol(), start, end, &load_cfg(both.path())).unwrap_err();
    assert_eq!(err, TapeError::HoldoutRequested);
}

#[test]
fn a_kline_file_without_count_is_refused() {
    let dir = tempfile::tempdir().unwrap();
    let mut spec = Day::good();
    spec.omit_count = true;
    write_day(dir.path(), &spec).unwrap();
    let err = Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap_err();
    assert!(
        matches!(err, TapeError::MissingColumn { ref name } if name == "count"),
        "{err:?}"
    );
}

#[test]
fn o1_overlay_row_replaces_the_stored_row() {
    let dir = tempfile::tempdir().unwrap();
    let scale = 100_000_000;
    let mut stored = Day::good();
    // Minute 1 is a stored filler: flat print, no trades. The other two are not.
    stored.volumes = Some(vec![2 * scale, 0, 2 * scale]);
    stored.counts = Some(vec![1, 0, 1]);
    write_day(dir.path(), &stored).unwrap();
    let start = day().start_us().micros();
    let path = dir.path().join("overlay.parquet");
    let close = 777 * scale;
    let mut row = OverlayRow::matching(start + 60_000_000, close);
    row.volume_ticks = scale;
    row.count = Some(7);
    write_overlay_row(&path, &row).unwrap();
    let mut cfg = load_cfg(dir.path());
    cfg.overlays.push(Overlay {
        dataset: "um-kline".to_owned(),
        path: path.clone(),
        sha256: file_sha(&path),
    });
    let tape = Tape::load(dir.path(), &symbol(), day(), day(), &cfg).unwrap();
    assert_eq!(tape.bars[1].close.ticks(), close);
    assert_eq!(tape.bars[0].close.ticks(), 100 * scale);
    assert_eq!(tape.bars[2].close.ticks(), 102 * scale);
    // Replacement is applied before filler status is read. The stored minute
    // was a filler; the overlay row has trades, so the loaded bar is a fill bar.
    assert!(!tape.bars[1].is_filler());
    assert_eq!(tape.bars[1].volume.ticks(), scale);
    assert_eq!(tape.bars[1].count, 7);
    assert_eq!(tape.bars[1].close_time.micros(), row.close_time_us);
    assert_eq!(tape.bars[1].available.micros(), row.available_us);
    assert_eq!(tape.bars[0].volume.ticks(), 2 * scale);
    assert_eq!(tape.bars[0].count, 1);
    assert!(!tape.bars[0].is_filler());
    assert_eq!(tape.overlays.len(), 1);
    assert_eq!(tape.overlays[0].dataset, "um-kline");
    assert_eq!(tape.overlays[0].sha256.len(), 64);
}

#[test]
fn overlay_sha_replaces_the_scale_check() {
    let start = day().start_us().micros();
    let open = start + 60_000_000;
    let close = 777 * 100_000_000;
    let cases = [
        (None, 1u32, "missing scale, schema 1"),
        (Some("1"), 2u32, "wrong scale, schema 2"),
    ];
    for (scale, schema_version, label) in cases {
        let dir = tempfile::tempdir().unwrap();
        write_day(dir.path(), &Day::good()).unwrap();
        let path = dir.path().join("overlay.parquet");
        let mut row = OverlayRow::matching(open, close);
        row.scale = scale;
        row.schema_version = schema_version;
        write_overlay_row(&path, &row).unwrap();
        let mut cfg = load_cfg(dir.path());
        cfg.overlays.push(Overlay {
            dataset: "um-kline".to_owned(),
            path: path.clone(),
            sha256: file_sha(&path),
        });
        let tape = Tape::load(dir.path(), &symbol(), day(), day(), &cfg)
            .unwrap_or_else(|err| panic!("{label}: {err}"));
        assert_eq!(tape.bars[1].close.ticks(), close, "{label}");
        assert_eq!(tape.bars[0].close.ticks(), 100 * 100_000_000, "{label}");
    }
}

#[test]
fn overlay_checks_symbol_interval_and_schema() {
    let start = day().start_us().micros();
    for fault in [
        OverlayFault::Symbol,
        OverlayFault::Interval,
        OverlayFault::Schema,
    ] {
        let dir = tempfile::tempdir().unwrap();
        write_day(dir.path(), &Day::good()).unwrap();
        let path = dir.path().join("overlay.parquet");
        let mut row = OverlayRow::matching(start, 100 * 100_000_000);
        fault.edit(&mut row);
        write_overlay_row(&path, &row).unwrap();
        let mut cfg = load_cfg(dir.path());
        cfg.overlays.push(Overlay {
            dataset: "um-kline".to_owned(),
            path: path.clone(),
            sha256: file_sha(&path),
        });
        let err = Tape::load(dir.path(), &symbol(), day(), day(), &cfg).unwrap_err();
        assert!(fault.matches(&err), "{fault:?}: {err:?}");
    }
}

#[derive(Clone, Copy, Debug)]
enum OverlayFault {
    Symbol,
    Interval,
    Schema,
}

impl OverlayFault {
    fn edit(self, row: &mut OverlayRow) {
        match self {
            Self::Symbol => row.symbol = "ETHUSDT",
            Self::Interval => row.interval_us = 1,
            Self::Schema => row.schema_version = 9,
        }
    }

    fn matches(self, err: &TapeError) -> bool {
        match self {
            Self::Symbol => matches!(err, TapeError::SymbolMismatch { .. }),
            Self::Interval => matches!(err, TapeError::Interval { got: 1 }),
            Self::Schema => matches!(err, TapeError::UnknownSchema { got: 9, .. }),
        }
    }
}

#[derive(Clone, Copy, Debug)]
enum OverlayClock {
    CloseTime,
    Available,
}

#[test]
fn overlay_clock_must_match_the_stored_row() {
    let start = day().start_us().micros();
    let open = start + 60_000_000;
    for fault in [OverlayClock::CloseTime, OverlayClock::Available] {
        let dir = tempfile::tempdir().unwrap();
        write_day(dir.path(), &Day::good()).unwrap();
        let path = dir.path().join("overlay.parquet");
        let mut row = OverlayRow::matching(open, 777 * 100_000_000);
        match fault {
            OverlayClock::CloseTime => row.close_time_us += 1_000,
            OverlayClock::Available => row.available_us += 1_000,
        }
        write_overlay_row(&path, &row).unwrap();
        let mut cfg = load_cfg(dir.path());
        cfg.overlays.push(Overlay {
            dataset: "um-kline".to_owned(),
            path: path.clone(),
            sha256: file_sha(&path),
        });
        let err = Tape::load(dir.path(), &symbol(), day(), day(), &cfg).unwrap_err();
        assert!(
            matches!(err, TapeError::OverlayShape { .. }),
            "{fault:?}: {err:?}"
        );
    }
}

#[test]
fn o2_overlay_sha_mismatch_is_refused() {
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    let path = dir.path().join("overlay.parquet");
    let start = day().start_us().micros();
    write_overlay(&path, start, 100 * 100_000_000).unwrap();
    let mut cfg = load_cfg(dir.path());
    cfg.overlays.push(Overlay {
        dataset: "um-kline".to_owned(),
        path,
        sha256: [0u8; 32],
    });
    let err = Tape::load(dir.path(), &symbol(), day(), day(), &cfg).unwrap_err();
    assert!(matches!(err, TapeError::OverlaySha { .. }), "{err:?}");
}

#[test]
fn o3_overlay_open_outside_the_grid_is_refused() {
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    let path = dir.path().join("overlay.parquet");
    let start = day().start_us().micros();
    write_overlay(&path, start + 10 * 60_000_000, 100 * 100_000_000).unwrap();
    let mut cfg = load_cfg(dir.path());
    cfg.overlays.push(Overlay {
        dataset: "um-kline".to_owned(),
        path: path.clone(),
        sha256: file_sha(&path),
    });
    let err = Tape::load(dir.path(), &symbol(), day(), day(), &cfg).unwrap_err();
    assert!(matches!(err, TapeError::OverlayShape { .. }), "{err:?}");
}

fn poison(root: &Path, dataset: &str, date: &str) {
    let path = root
        .join("parquet")
        .join(dataset)
        .join(format!("symbol={SYMBOL}"))
        .join(format!("date={date}"))
        .join("part.parquet");
    fs::create_dir_all(path.parent().expect("parent")).unwrap();
    fs::write(&path, b"PANIC_IF_READ").unwrap();
}

fn file_sha(path: &Path) -> [u8; 32] {
    let bytes = fs::read(path).unwrap();
    let digest = Sha256::digest(bytes);
    let mut out = [0u8; 32];
    out.copy_from_slice(&digest);
    out
}

fn write_custom_kline_file(
    path: &Path,
    opens_us: &[i64],
    closes_us: &[i64],
    avails_us: &[i64],
    ohlc: &[(i64, i64, i64, i64)],
    counts: &[i64],
) {
    use arrow_array::{ArrayRef, Int64Array, RecordBatch, StringArray, UInt32Array};
    use arrow_schema::{DataType, Field, Schema};
    use parquet::arrow::ArrowWriter;
    use std::sync::Arc;

    let n = opens_us.len();
    let fields = vec![
        Field::new("symbol", DataType::Utf8, false),
        Field::new("interval_us", DataType::Int64, false),
        Field::new("open_time_us", DataType::Int64, false),
        Field::new("close_time_us", DataType::Int64, false),
        Field::new("available_ts_us", DataType::Int64, false),
        Field::new("open_ticks", DataType::Int64, false),
        Field::new("high_ticks", DataType::Int64, false),
        Field::new("low_ticks", DataType::Int64, false),
        Field::new("close_ticks", DataType::Int64, false),
        Field::new("volume_ticks", DataType::Int64, false),
        Field::new("count", DataType::Int64, false),
        Field::new("schema_version", DataType::UInt32, false),
    ];
    let columns: Vec<ArrayRef> = vec![
        Arc::new(StringArray::from(vec![SYMBOL.to_owned(); n])),
        Arc::new(Int64Array::from(vec![60_000_000i64; n])),
        Arc::new(Int64Array::from(opens_us.to_vec())),
        Arc::new(Int64Array::from(closes_us.to_vec())),
        Arc::new(Int64Array::from(avails_us.to_vec())),
        Arc::new(Int64Array::from(
            ohlc.iter().map(|r| r.0).collect::<Vec<_>>(),
        )),
        Arc::new(Int64Array::from(
            ohlc.iter().map(|r| r.1).collect::<Vec<_>>(),
        )),
        Arc::new(Int64Array::from(
            ohlc.iter().map(|r| r.2).collect::<Vec<_>>(),
        )),
        Arc::new(Int64Array::from(
            ohlc.iter().map(|r| r.3).collect::<Vec<_>>(),
        )),
        Arc::new(Int64Array::from(vec![100_000_000i64; n])),
        Arc::new(Int64Array::from(counts.to_vec())),
        Arc::new(UInt32Array::from(vec![2u32; n])),
    ];
    let mut meta = std::collections::HashMap::new();
    meta.insert("parangsae.scale".to_owned(), "100000000".to_owned());
    let schema = Arc::new(Schema::new_with_metadata(fields, meta));
    let batch = RecordBatch::try_new(schema.clone(), columns).unwrap();
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    let file = fs::File::create(path).unwrap();
    let mut writer = ArrowWriter::try_new(file, schema, None).unwrap();
    writer.write(&batch).unwrap();
    writer.close().unwrap();
}

fn write_custom_funding_file(path: &Path, times_us: &[i64], intervals_h: &[i64]) {
    use arrow_array::{ArrayRef, Int64Array, RecordBatch, StringArray, UInt32Array};
    use arrow_schema::{DataType, Field, Schema};
    use parquet::arrow::ArrowWriter;
    use std::sync::Arc;

    let n = times_us.len();
    let fields = vec![
        Field::new("symbol", DataType::Utf8, false),
        Field::new("funding_time_us", DataType::Int64, false),
        Field::new("interval_hours", DataType::Int64, false),
        Field::new("rate_ticks", DataType::Int64, false),
        Field::new("available_ts_us", DataType::Int64, false),
        Field::new("event_ts_us", DataType::Int64, false),
        Field::new("schema_version", DataType::UInt32, false),
    ];
    let avails: Vec<i64> = times_us.iter().map(|t| t + 60_000_000).collect();
    let columns: Vec<ArrayRef> = vec![
        Arc::new(StringArray::from(vec![SYMBOL.to_owned(); n])),
        Arc::new(Int64Array::from(times_us.to_vec())),
        Arc::new(Int64Array::from(intervals_h.to_vec())),
        Arc::new(Int64Array::from(vec![10_000i64; n])),
        Arc::new(Int64Array::from(avails)),
        Arc::new(Int64Array::from(times_us.to_vec())),
        Arc::new(UInt32Array::from(vec![3u32; n])),
    ];
    let mut meta = std::collections::HashMap::new();
    meta.insert("parangsae.scale".to_owned(), "100000000".to_owned());
    let schema = Arc::new(Schema::new_with_metadata(fields, meta));
    let batch = RecordBatch::try_new(schema.clone(), columns).unwrap();
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    let file = fs::File::create(path).unwrap();
    let mut writer = ArrowWriter::try_new(file, schema, None).unwrap();
    writer.write(&batch).unwrap();
    writer.close().unwrap();
}

fn kline_part(root: &Path, dataset: &str) -> PathBuf {
    root.join("parquet")
        .join(dataset)
        .join(format!("symbol={SYMBOL}"))
        .join(format!("date={DAY}"))
        .join("part.parquet")
}

#[test]
fn tape_rejects_lookahead_available_zero_price_bad_ohlc_negative_count_and_unsorted_bars() {
    let start = day().start_us().micros();
    let s = 100_000_000i64;
    let m = 60_000_000i64;

    // 1. Lookahead available_ts == open_time_us (before close + 1ms)
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    write_custom_kline_file(
        &kline_part(dir.path(), "um-kline"),
        &[start],
        &[start + m - 1_000],
        &[start],
        &[(100 * s, 100 * s, 100 * s, 100 * s)],
        &[1],
    );
    assert!(
        matches!(
            Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())),
            Err(TapeError::LookaheadAvailable { .. })
        ),
        "available_ts before bar close must be rejected"
    );

    // 2. Zero price
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    write_custom_kline_file(
        &kline_part(dir.path(), "um-kline"),
        &[start],
        &[start + m - 1_000],
        &[start + m],
        &[(0, 100 * s, 0, 100 * s)],
        &[1],
    );
    assert!(
        matches!(
            Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())),
            Err(TapeError::BadPrice { .. })
        ),
        "zero price must be rejected"
    );

    // 3. Corrupt OHLC (high < low)
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    write_custom_kline_file(
        &kline_part(dir.path(), "um-kline"),
        &[start],
        &[start + m - 1_000],
        &[start + m],
        &[(100 * s, 90 * s, 110 * s, 100 * s)],
        &[1],
    );
    assert!(
        matches!(
            Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())),
            Err(TapeError::BadOhlc { .. })
        ),
        "invalid OHLC order must be rejected"
    );

    // 4. Negative trade count
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    write_custom_kline_file(
        &kline_part(dir.path(), "um-kline"),
        &[start],
        &[start + m - 1_000],
        &[start + m],
        &[(100 * s, 100 * s, 100 * s, 100 * s)],
        &[-1],
    );
    assert!(
        matches!(
            Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())),
            Err(TapeError::BadCount { count: -1, .. })
        ),
        "negative trade count must be rejected"
    );

    // 5. Duplicate / unsorted open_time
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    write_custom_kline_file(
        &kline_part(dir.path(), "um-kline"),
        &[start + m, start],
        &[start + 2 * m - 1_000, start + m - 1_000],
        &[start + 2 * m, start + m],
        &[
            (100 * s, 100 * s, 100 * s, 100 * s),
            (100 * s, 100 * s, 100 * s, 100 * s),
        ],
        &[1, 1],
    );
    assert!(
        matches!(
            Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())),
            Err(TapeError::NonMonotonic { .. })
        ),
        "unsorted bars must be rejected"
    );
}

#[test]
fn tape_loads_real_binance_2024_and_2025_days_when_present() {
    let root = PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../../data");
    let d24_start = UtcDate::parse("2024-01-10").unwrap();
    let d24_end = UtcDate::parse("2024-01-19").unwrap();
    let d25 = UtcDate::parse("2025-09-29").unwrap();
    let d25_end = UtcDate::parse("2025-09-30").unwrap();
    if !root
        .join("parquet/um-kline/symbol=BTCUSDT/date=2024-01-10/part.parquet")
        .is_file()
    {
        return;
    }
    // 10 days exercises the multi-thread chunked parallel loader and cross-chunk monotonicity checks.
    let tape24 = Tape::load(&root, &symbol(), d24_start, d24_end, &load_cfg(&root)).unwrap();
    assert_eq!(tape24.bars.len(), 10 * 1_440);
    assert_eq!(tape24.funding.len(), 30);
    for pair in tape24.bars.windows(2) {
        assert!(pair[0].open_time < pair[1].open_time);
    }
    if root
        .join("parquet/um-kline/symbol=BTCUSDT/date=2025-09-30/part.parquet")
        .is_file()
    {
        let tape25 = Tape::load(&root, &symbol(), d25, d25_end, &load_cfg(&root)).unwrap();
        assert_eq!(tape25.bars.len(), 2_880);
        assert_eq!(tape25.funding.len(), 6);
    }
    if root
        .join("parquet/spot-kline/symbol=BTCUSDT/date=2024-01-10/part.parquet")
        .is_file()
    {
        let holdout = UtcDate::parse("2025-10-01").unwrap().start_us();
        let spot24 = Tape::load_spot_klines(&root, &symbol(), d24_start, d24_end, holdout).unwrap();
        assert_eq!(spot24.len(), 10 * 1_440);
        for bar in &spot24 {
            assert!(bar.available.micros() > bar.close_time.micros());
            assert!(bar.available.micros() >= bar.open_time.micros() + 60_000_000);
        }
    }
    if root
        .join("parquet/spot-kline/symbol=BTCUSDT/date=2025-09-30/part.parquet")
        .is_file()
    {
        let holdout = UtcDate::parse("2025-10-01").unwrap().start_us();
        let spot25 = Tape::load_spot_klines(&root, &symbol(), d25, d25_end, holdout).unwrap();
        assert_eq!(spot25.len(), 2_880);
        for bar in &spot25 {
            assert!(bar.available.micros() > bar.close_time.micros());
            assert!(bar.available.micros() >= bar.open_time.micros() + 60_000_000);
        }
    }
}

#[test]
fn mark_price_kline_rejects_high_below_close_and_spot_kline_rejects_avail_eq_close() {
    let start = day().start_us().micros();
    let s = 100_000_000i64;
    let m = 60_000_000i64;

    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    write_custom_kline_file(
        &kline_part(dir.path(), "mark-price-kline"),
        &[start],
        &[start + m - 1_000],
        &[start + m],
        &[(100 * s, 100 * s, 100 * s, 200 * s)],
        &[1],
    );
    assert!(
        matches!(
            Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())),
            Err(TapeError::BadOhlc { .. })
        ),
        "mark-price-kline with high < close must be rejected"
    );

    let spot_dir = tempfile::tempdir().unwrap();
    write_custom_kline_file(
        &kline_part(spot_dir.path(), "spot-kline"),
        &[start],
        &[start + m - 1_000],
        &[start + m - 1_000],
        &[(100 * s, 105 * s, 99 * s, 102 * s)],
        &[1],
    );
    let holdout = UtcDate::parse("2025-10-01").unwrap().start_us();
    assert!(
        matches!(
            Tape::load_spot_klines(spot_dir.path(), &symbol(), day(), day(), holdout),
            Err(TapeError::LookaheadAvailable { .. })
        ),
        "spot-kline with available == close must be rejected"
    );
}

#[test]
fn tape_rejects_invalid_funding_interval_off_grid_and_duplicate_stamps() {
    let start = day().start_us().micros();

    // 1. interval_hours == 0
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    write_custom_funding_file(&kline_part(dir.path(), "funding-rate"), &[start], &[0]);
    assert_eq!(
        Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap_err(),
        TapeError::FundingInterval { got: 0 }
    );

    // 2. Off-grid funding_time (+13 minutes off 8h slot)
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    let off = start + 13 * 60_000_000;
    write_custom_funding_file(&kline_part(dir.path(), "funding-rate"), &[off], &[8]);
    assert_eq!(
        Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).unwrap_err(),
        TapeError::OffGrid {
            funding_time: UtcMicros::from_micros(off)
        }
    );

    // 3. Duplicate funding_time
    let dir = tempfile::tempdir().unwrap();
    write_day(dir.path(), &Day::good()).unwrap();
    write_custom_funding_file(
        &kline_part(dir.path(), "funding-rate"),
        &[start, start],
        &[8, 8],
    );
    assert!(
        Tape::load(dir.path(), &symbol(), day(), day(), &load_cfg(dir.path())).is_err(),
        "duplicate funding timestamps must be rejected"
    );
}

#[test]
fn midday_holdout_boundary_refuses_before_reading_poison_file() {
    let dir = tempfile::tempdir().unwrap();
    for dataset in ["um-kline", "mark-price-kline", "funding-rate"] {
        poison(dir.path(), dataset, "2025-10-01");
    }
    let d = UtcDate::parse("2025-10-01").unwrap();
    let mut cfg = load_cfg(dir.path());
    cfg.holdout_start = UtcMicros::from_micros(d.start_us().micros() + 12 * 3_600_000_000);
    assert_eq!(
        Tape::load(dir.path(), &symbol(), d, d, &cfg).unwrap_err(),
        TapeError::HoldoutRequested
    );
}
