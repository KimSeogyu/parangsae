mod common;

use common::{bar, d, inst, px, qt, sym, ts_at};
use parangsae_backtestkit::{BacktestError, MarketBar, MarketDataStore, TRADFI_HOLDOUT_START_US};
use parangsae_pit::{AssetLifetime, PitError};

#[test]
fn bt001_monotonic_valid_series_builds() {
    let bars = vec![
        bar("SPY", "2024-01-02", 0, [100, 102, 99, 101, 1000]),
        bar("SPY", "2024-01-03", 1, [101, 104, 100, 103, 1200]),
    ];
    let store = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], bars, false, false, true)
        .expect("valid store");
    assert_eq!(store.dates().len(), 2);
}

#[test]
fn bt002_duplicate_instrument_rejected() {
    let err = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01"), inst("SPY", "2020-01-01")],
        vec![],
        false,
        false,
        true,
    )
    .expect_err("duplicate");
    assert!(matches!(err, BacktestError::DuplicateInstrument(_)));
}

#[test]
fn bt003_unknown_instrument_bar_rejected() {
    let bars = vec![bar("QQQ", "2024-01-02", 0, [100, 102, 99, 101, 1000])];
    let err = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], bars, false, false, true)
        .expect_err("unknown");
    assert!(matches!(err, BacktestError::UnknownInstrument(_)));
}

#[test]
fn bt004_non_monotonic_timestamp_rejected() {
    let b1 = bar("SPY", "2024-01-02", 1, [100, 102, 99, 101, 1000]);
    let b2 = bar("SPY", "2024-01-03", 1, [101, 104, 100, 103, 1200]);
    let err = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        vec![b1, b2],
        false,
        false,
        true,
    )
    .expect_err("non-monotonic");
    assert_eq!(err, BacktestError::Pit(PitError::NonMonotonicTimestamp));
}

#[test]
fn bt005_reversed_timestamp_rejected() {
    let b1 = bar("SPY", "2024-01-02", 5, [100, 102, 99, 101, 1000]);
    let b2 = bar("SPY", "2024-01-03", 4, [101, 104, 100, 103, 1200]);
    let err = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        vec![b1, b2],
        false,
        false,
        true,
    )
    .expect_err("reversed");
    assert_eq!(err, BacktestError::Pit(PitError::NonMonotonicTimestamp));
}

#[test]
fn bt006_invalid_ohlc_high_below_open_rejected() {
    let b = bar("SPY", "2024-01-02", 0, [105, 102, 99, 101, 1000]);
    let err = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], vec![b], false, false, true)
        .expect_err("bad ohlc");
    assert_eq!(err, BacktestError::Pit(PitError::InvalidOhlc));
}

#[test]
fn bt007_invalid_ohlc_low_above_close_rejected() {
    let b = bar("SPY", "2024-01-02", 0, [100, 105, 99, 98, 1000]);
    let err = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], vec![b], false, false, true)
        .expect_err("bad ohlc");
    assert_eq!(err, BacktestError::Pit(PitError::InvalidOhlc));
}

#[test]
fn bt008_zero_price_rejected() {
    let b = MarketBar {
        symbol: sym("SPY"),
        date: d("2024-01-02"),
        timestamps: ts_at(1000),
        open: px(10),
        high: px(10),
        low: px(0),
        close: px(10),
        volume: qt(100),
        is_halted: false,
    };
    let err = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], vec![b], false, false, true)
        .expect_err("zero price");
    assert_eq!(err, BacktestError::Pit(PitError::NonPositivePrice));
}

#[test]
fn bt009_double_split_adjustment_refused() {
    let err = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], vec![], true, true, true)
        .expect_err("double adjust");
    assert_eq!(err, BacktestError::Pit(PitError::DoubleSplitAdjustment));
}

#[test]
fn bt010_pre_ipo_bar_refused() {
    let b = bar("NEW", "2024-01-02", 0, [50, 51, 49, 50, 500]);
    let err = MarketDataStore::build(vec![inst("NEW", "2024-02-01")], vec![b], false, false, true)
        .expect_err("pre ipo");
    assert_eq!(err, BacktestError::Pit(PitError::OutsideAssetLifetime));
}

#[test]
fn bt011_post_delist_bar_refused() {
    let mut cfg = inst("OLD", "2020-01-01");
    cfg.lifetime = AssetLifetime {
        ipo_date: d("2020-01-01"),
        delist_date: Some(d("2024-01-05")),
    };
    let b = bar("OLD", "2024-01-06", 1, [10, 11, 9, 10, 100]);
    let err =
        MarketDataStore::build(vec![cfg], vec![b], false, false, true).expect_err("post delist");
    assert_eq!(err, BacktestError::Pit(PitError::OutsideAssetLifetime));
}

#[test]
fn bt012_sparse_multi_asset_calendar_union() {
    let bars = vec![
        bar("AAA", "2024-01-02", 0, [100, 101, 99, 100, 1000]),
        bar("BBB", "2024-01-03", 1, [50, 51, 49, 50, 1000]),
        bar("AAA", "2024-01-04", 2, [101, 102, 100, 101, 1000]),
    ];
    let store = MarketDataStore::build(
        vec![inst("AAA", "2020-01-01"), inst("BBB", "2020-01-01")],
        bars,
        false,
        false,
        true,
    )
    .expect("sparse");
    assert_eq!(store.dates().len(), 3);
    assert!(store.bar_on(&sym("AAA"), d("2024-01-03")).is_none());
    assert!(store.bar_on(&sym("BBB"), d("2024-01-03")).is_some());
}

#[test]
fn bt013_holdout_fence_refuses_future_timestamp() {
    let b = MarketBar {
        symbol: sym("SPY"),
        date: d("2026-11-01"),
        timestamps: ts_at(TRADFI_HOLDOUT_START_US),
        open: px(100),
        high: px(101),
        low: px(99),
        close: px(100),
        volume: qt(1000),
        is_halted: false,
    };
    let err = MarketDataStore::build(vec![inst("SPY", "2020-01-01")], vec![b], false, false, true)
        .expect_err("holdout");
    assert!(matches!(err, BacktestError::HoldoutTimestampRefused { .. }));
}

#[test]
fn bt014_duplicate_bar_date_rejected() {
    let b1 = bar("SPY", "2024-01-02", 0, [100, 102, 99, 101, 1000]);
    let b2 = bar("SPY", "2024-01-02", 1, [101, 103, 100, 102, 1000]);
    let err = MarketDataStore::build(
        vec![inst("SPY", "2020-01-01")],
        vec![b1, b2],
        false,
        false,
        true,
    )
    .expect_err("dup date");
    assert!(matches!(err, BacktestError::InvalidConfig(_)));
}

#[test]
fn bt015_zero_volume_halted_bar_allowed_in_store() {
    let mut b = bar("SPY", "2024-01-02", 0, [100, 100, 100, 100, 0]);
    b.is_halted = true;
    let store =
        MarketDataStore::build(vec![inst("SPY", "2020-01-01")], vec![b], false, false, true)
            .expect("halted allowed");
    assert!(
        store
            .bar_on(&sym("SPY"), d("2024-01-02"))
            .expect("bar")
            .is_halted
    );
}
