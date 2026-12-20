use parangsae_core::{
    AvailableTs, EventTs, Price, Qty, Ratio, ReceivedTs, Symbol, Timestamps, UtcDate, UtcMicros,
    SCALE,
};
use parangsae_pit::{
    adjust_shares_for_splits, check_cik_continuity, check_not_double_adjusted, check_yield_sanity,
    select_latest_pit, validate_bar_series, AssetLifetime, CikLineage, OhlcBarRecord, PeriodKey,
    PeriodicForm, PitError, RawFact, SplitEvent, SplitRatio,
};
use proptest::prelude::*;

fn d(text: &str) -> UtcDate {
    UtcDate::parse(text).expect("valid test date")
}

fn ts_pair(micros: i64) -> Timestamps {
    let t = UtcMicros::from_micros(micros);
    Timestamps {
        event_ts: EventTs::from_micros(t),
        available_ts: AvailableTs::from_micros(t),
        received_ts: ReceivedTs::from_micros(t),
    }
}

fn p(whole: i64) -> Price {
    Price::from_ticks(whole * SCALE as i64).expect("valid price")
}

fn q(whole: i64) -> Qty {
    Qty::from_ticks(whole * SCALE as i64).expect("valid qty")
}

#[test]
fn pit01_periodic_form_filter_rejects_non_periodic() {
    assert_eq!(PeriodicForm::parse("10-K"), Some(PeriodicForm::Form10K));
    assert_eq!(PeriodicForm::parse("10-Q"), Some(PeriodicForm::Form10Q));
    assert_eq!(PeriodicForm::parse("10-K/A"), Some(PeriodicForm::Form10KA));
    assert_eq!(PeriodicForm::parse("10-Q/A"), Some(PeriodicForm::Form10QA));
    assert_eq!(PeriodicForm::parse("8-K"), None);
    assert_eq!(PeriodicForm::parse("S-1"), None);
    assert_eq!(PeriodicForm::parse("DEF 14A"), None);
}

#[test]
fn pit02_select_latest_pit_filters_future_filings_and_non_periodic() {
    let facts = vec![
        RawFact {
            start: d("2023-01-01"),
            end: d("2023-12-31"),
            filed: d("2024-02-15"),
            form: "10-K".to_owned(),
            value_ticks: 100,
        },
        RawFact {
            start: d("2023-01-01"),
            end: d("2023-12-31"),
            filed: d("2024-05-01"),
            form: "10-K/A".to_owned(),
            value_ticks: 110,
        },
        RawFact {
            start: d("2023-01-01"),
            end: d("2023-12-31"),
            filed: d("2024-03-01"),
            form: "8-K".to_owned(),
            value_ticks: 999,
        },
    ];
    let key = PeriodKey {
        start: d("2023-01-01"),
        end: d("2023-12-31"),
    };
    let early = select_latest_pit(&facts, d("2024-03-15")).expect("early ok");
    assert_eq!(early[&key].value_ticks, 100);
    assert_eq!(early[&key].form, PeriodicForm::Form10K);

    let late = select_latest_pit(&facts, d("2024-05-01")).expect("late ok");
    assert_eq!(late[&key].value_ticks, 110);
    assert_eq!(late[&key].form, PeriodicForm::Form10KA);
}

#[test]
fn pit03_comparative_repost_rejected_when_as_of_before_repost() {
    let facts = vec![
        RawFact {
            start: d("2022-01-01"),
            end: d("2022-12-31"),
            filed: d("2023-02-20"),
            form: "10-K".to_owned(),
            value_ticks: 500,
        },
        RawFact {
            start: d("2022-01-01"),
            end: d("2022-12-31"),
            filed: d("2024-02-20"),
            form: "10-K".to_owned(),
            value_ticks: 420,
        },
    ];
    let key = PeriodKey {
        start: d("2022-01-01"),
        end: d("2022-12-31"),
    };
    let as_of_2023 = select_latest_pit(&facts, d("2023-12-31")).expect("ok");
    assert_eq!(as_of_2023[&key].value_ticks, 500);
}

#[test]
fn pit04_same_day_conflicting_filing_returns_error() {
    let facts = vec![
        RawFact {
            start: d("2023-01-01"),
            end: d("2023-03-31"),
            filed: d("2023-05-10"),
            form: "10-Q".to_owned(),
            value_ticks: 100,
        },
        RawFact {
            start: d("2023-01-01"),
            end: d("2023-03-31"),
            filed: d("2023-05-10"),
            form: "10-Q/A".to_owned(),
            value_ticks: 105,
        },
    ];
    assert_eq!(
        select_latest_pit(&facts, d("2023-06-01")),
        Err(PitError::ConflictingSameDayFiling {
            start: d("2023-01-01"),
            end: d("2023-03-31"),
            filed: d("2023-05-10"),
        })
    );
}

#[test]
fn pit05_same_day_duplicate_identical_value_is_idempotent() {
    let facts = vec![
        RawFact {
            start: d("2023-01-01"),
            end: d("2023-03-31"),
            filed: d("2023-05-10"),
            form: "10-Q".to_owned(),
            value_ticks: 100,
        },
        RawFact {
            start: d("2023-01-01"),
            end: d("2023-03-31"),
            filed: d("2023-05-10"),
            form: "10-Q".to_owned(),
            value_ticks: 100,
        },
    ];
    let out = select_latest_pit(&facts, d("2023-06-01")).expect("identical ok");
    assert_eq!(out.len(), 1);
}

#[test]
fn pit06_reversed_period_is_rejected() {
    let facts = vec![RawFact {
        start: d("2023-06-01"),
        end: d("2023-05-01"),
        filed: d("2023-07-01"),
        form: "10-Q".to_owned(),
        value_ticks: 1,
    }];
    assert_eq!(
        select_latest_pit(&facts, d("2023-08-01")),
        Err(PitError::InvalidPeriod)
    );
}

#[test]
fn pit07_predecessor_cik_continuity_guard() {
    let lineage = CikLineage {
        symbol: "AVGO".to_owned(),
        current_cik: "0001730168".to_owned(),
        predecessor_cik: Some("0001441634".to_owned()),
        effective_date: d("2018-04-04"),
    };
    assert!(check_cik_continuity(&lineage, &["0001441634", "0001730168"], d("2020-01-01")).is_ok());
    assert_eq!(
        check_cik_continuity(&lineage, &["0001730168"], d("2020-01-01")),
        Err(PitError::PredecessorCikGap {
            symbol: "AVGO".to_owned(),
        })
    );
    assert!(check_cik_continuity(&lineage, &["0001730168"], d("2018-01-01")).is_ok());
}

#[test]
fn pit08_split_ratio_rejects_non_positive() {
    assert!(matches!(
        SplitRatio::new(0, 1),
        Err(PitError::InvalidSplitRatio { .. })
    ));
    assert!(matches!(
        SplitRatio::new(2, 0),
        Err(PitError::InvalidSplitRatio { .. })
    ));
    assert!(matches!(
        SplitRatio::new(-2, 1),
        Err(PitError::InvalidSplitRatio { .. })
    ));
    assert!(SplitRatio::new(10, 1).is_ok());
}

#[test]
fn pit09_adjust_shares_applies_only_in_open_closed_window() {
    let splits = vec![
        SplitEvent {
            effective_date: d("2023-12-31"),
            ratio: SplitRatio::new(2, 1).expect("ok"),
        },
        SplitEvent {
            effective_date: d("2024-06-10"),
            ratio: SplitRatio::new(10, 1).expect("ok"),
        },
        SplitEvent {
            effective_date: d("2024-09-01"),
            ratio: SplitRatio::new(3, 1).expect("ok"),
        },
    ];
    let (adj, factor) =
        adjust_shares_for_splits(100 * SCALE, d("2023-12-31"), d("2024-06-10"), &splits)
            .expect("ok");
    assert_eq!(adj, 1_000 * SCALE);
    assert_eq!(factor.numerator, 10);
    assert_eq!(factor.denominator, 1);
}

#[test]
fn pit10_adjust_shares_reverse_split_exact_rational() {
    let splits = vec![SplitEvent {
        effective_date: d("2024-03-01"),
        ratio: SplitRatio::new(1, 3).expect("ok"),
    }];
    let (adj, factor) =
        adjust_shares_for_splits(300 * SCALE, d("2024-01-01"), d("2024-04-01"), &splits)
            .expect("ok");
    assert_eq!(adj, 100 * SCALE);
    assert_eq!(factor.numerator, 1);
    assert_eq!(factor.denominator, 3);
}

#[test]
fn pit11_double_split_adjustment_guard() {
    assert!(check_not_double_adjusted(false, true).is_ok());
    assert!(check_not_double_adjusted(true, false).is_ok());
    assert!(check_not_double_adjusted(false, false).is_ok());
    assert_eq!(
        check_not_double_adjusted(true, true),
        Err(PitError::DoubleSplitAdjustment)
    );
}

#[test]
fn pit12_yield_sanity_check_rejects_extreme_ratio() {
    let sym = Symbol::new("NVDA").expect("sym");
    let max = Ratio::from_ticks(2 * SCALE as i64);
    assert!(check_yield_sanity(&sym, Ratio::from_ticks(SCALE as i64 / 2), max).is_ok());
    assert!(check_yield_sanity(&sym, Ratio::from_ticks(-2 * SCALE as i64), max).is_ok());
    assert_eq!(
        check_yield_sanity(&sym, Ratio::from_ticks(12 * SCALE as i64), max),
        Err(PitError::YieldOutOfBounds {
            symbol: "NVDA".to_owned(),
            yield_ticks: 12 * SCALE as i64,
            max_abs_ticks: 2 * SCALE as i64,
        })
    );
}

#[test]
fn pit13_asset_lifetime_bounds() {
    let life = AssetLifetime {
        ipo_date: d("2020-05-01"),
        delist_date: Some(d("2023-10-15")),
    };
    assert!(!life.is_tradable_on(d("2020-04-30")));
    assert!(life.is_tradable_on(d("2020-05-01")));
    assert!(life.is_tradable_on(d("2023-10-15")));
    assert!(!life.is_tradable_on(d("2023-10-16")));
}

#[test]
fn pit14_validate_bar_series_catches_ohlc_and_monotonic_violations() {
    let good = vec![
        OhlcBarRecord {
            date: d("2024-01-02"),
            timestamps: ts_pair(1_000),
            open: p(100),
            high: p(105),
            low: p(98),
            close: p(102),
            volume: q(1_000),
        },
        OhlcBarRecord {
            date: d("2024-01-03"),
            timestamps: ts_pair(2_000),
            open: p(102),
            high: p(106),
            low: p(101),
            close: p(104),
            volume: q(1_200),
        },
    ];
    let life = AssetLifetime {
        ipo_date: d("2024-01-01"),
        delist_date: Some(d("2024-01-10")),
    };
    assert!(validate_bar_series(&good, Some(life)).is_ok());

    let mut bad_ohlc = good.clone();
    bad_ohlc[0].high = p(99);
    assert_eq!(
        validate_bar_series(&bad_ohlc, None),
        Err(PitError::InvalidOhlc)
    );

    let mut bad_ts = good.clone();
    bad_ts[1].timestamps = ts_pair(1_000);
    assert_eq!(
        validate_bar_series(&bad_ts, None),
        Err(PitError::NonMonotonicTimestamp)
    );

    let mut bad_price = good.clone();
    bad_price[0].low = Price::from_ticks(0).expect("zero");
    assert_eq!(
        validate_bar_series(&bad_price, None),
        Err(PitError::NonPositivePrice)
    );

    let narrow_life = AssetLifetime {
        ipo_date: d("2024-01-03"),
        delist_date: None,
    };
    assert_eq!(
        validate_bar_series(&good, Some(narrow_life)),
        Err(PitError::OutsideAssetLifetime)
    );
}

#[test]
fn pit15_adjust_shares_overflow_fails_closed() {
    let splits = vec![SplitEvent {
        effective_date: d("2024-02-01"),
        ratio: SplitRatio::new(i64::MAX, 1).expect("ok"),
    }];
    assert_eq!(
        adjust_shares_for_splits(i128::MAX / 2, d("2024-01-01"), d("2024-03-01"), &splits),
        Err(PitError::ArithmeticOverflow)
    );
}

#[test]
fn pit16_mutation_boundaries_for_filings_ohlc_and_display() {
    // Same-day period (start == end) is valid; kills `raw.start > raw.end` -> `>=`.
    let single_day = vec![RawFact {
        form: "10-Q".to_owned(),
        start: d("2024-03-31"),
        end: d("2024-03-31"),
        filed: d("2024-05-01"),
        value_ticks: 42,
    }];
    assert_eq!(
        select_latest_pit(&single_day, d("2024-05-01"))
            .expect("ok")
            .len(),
        1
    );

    // Exact effective_date requires predecessor CIK; kills `as_of < effective_date` -> `<=`.
    let lineage = CikLineage {
        symbol: "META".to_owned(),
        current_cik: "0001326801".to_owned(),
        predecessor_cik: Some("0000000001".to_owned()),
        effective_date: d("2021-10-28"),
    };
    assert_eq!(
        check_cik_continuity(&lineage, &["0001326801"], d("2021-10-28")),
        Err(PitError::PredecessorCikGap {
            symbol: "META".to_owned(),
        })
    );

    // Flat bar (open == high == low == close, volume == 0) is valid; kills `>`/`<` -> `>=`/`<=`
    // and tests every individual OHLC/zero-price rejection branch.
    let flat = OhlcBarRecord {
        date: d("2024-01-02"),
        timestamps: ts_pair(1_000),
        open: p(100),
        high: p(100),
        low: p(100),
        close: p(100),
        volume: q(0),
    };
    assert!(validate_bar_series(std::slice::from_ref(&flat), None).is_ok());

    let mut zero_open = flat;
    zero_open.open = Price::from_ticks(0).expect("0");
    assert_eq!(
        validate_bar_series(&[zero_open], None),
        Err(PitError::NonPositivePrice)
    );

    let mut low_gt_open = flat;
    low_gt_open.open = p(99);
    low_gt_open.high = p(105);
    low_gt_open.low = p(100);
    low_gt_open.close = p(102);
    assert_eq!(
        validate_bar_series(&[low_gt_open], None),
        Err(PitError::InvalidOhlc)
    );

    let mut low_gt_close = flat;
    low_gt_close.open = p(102);
    low_gt_close.high = p(105);
    low_gt_close.low = p(100);
    low_gt_close.close = p(99);
    assert_eq!(
        validate_bar_series(&[low_gt_close], None),
        Err(PitError::InvalidOhlc)
    );

    let mut high_lt_open = flat;
    high_lt_open.open = p(106);
    high_lt_open.high = p(105);
    high_lt_open.low = p(100);
    high_lt_open.close = p(102);
    assert_eq!(
        validate_bar_series(&[high_lt_open], None),
        Err(PitError::InvalidOhlc)
    );

    let mut high_lt_close = flat;
    high_lt_close.open = p(102);
    high_lt_close.high = p(105);
    high_lt_close.low = p(100);
    high_lt_close.close = p(106);
    assert_eq!(
        validate_bar_series(&[high_lt_close], None),
        Err(PitError::InvalidOhlc)
    );

    // Non-empty Display representation.
    assert!(!PitError::InvalidOhlc.to_string().is_empty());
}

proptest! {
    #[test]
    fn pit_prop_split_round_trip_exact_multiples(
        lots in 1i64..100_000,
        num in 2i64..10,
        den in 2i64..10,
    ) {
        let shares = i128::from(lots) * i128::from(den);
        let splits = vec![SplitEvent {
            effective_date: d("2024-02-01"),
            ratio: SplitRatio::new(num, den).expect("ok"),
        }];
        let (adj, factor) = adjust_shares_for_splits(
            shares,
            d("2024-01-01"),
            d("2024-03-01"),
            &splits,
        ).expect("ok");
        prop_assert_eq!(adj, i128::from(lots) * i128::from(num));
        prop_assert_eq!(adj * factor.denominator, shares * factor.numerator);
    }
}
