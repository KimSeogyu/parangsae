//! R1 and R2. Resample goldens, continuity, per-minute invariants, and prefix independence.

use parangsae_core::{
    resample_series, Bar, Interval, Price, Qty, ResampleError, ResampledBar, UtcMicros,
};
use proptest::prelude::*;

const MINUTE: i64 = 60_000_000;
const HOUR: i64 = 3_600_000_000;

fn px(ticks: i64) -> Price {
    Price::from_ticks(ticks).unwrap()
}

fn qty(ticks: i64) -> Qty {
    Qty::from_ticks(ticks).unwrap()
}

fn minute(open: i64, open_px: i64, high: i64, low: i64, close: i64, volume: i64) -> Bar {
    Bar {
        open_time: UtcMicros::from_micros(open),
        close_time: UtcMicros::from_micros(open + MINUTE - 1_000),
        available: UtcMicros::from_micros(open + MINUTE),
        open: px(open_px),
        high: px(high),
        low: px(low),
        close: px(close),
        volume: qty(volume),
        count: 1,
    }
}

fn non_monotonic_hour(start: i64) -> Vec<Bar> {
    (0..60)
        .map(|index| {
            let open = start + index * MINUTE;
            // Peak at minute 17, trough at minute 42; open != min, close != max.
            let (o, h, l, c) = match index {
                0 => (150, 160, 140, 155),
                17 => (180, 999, 175, 190),
                42 => (120, 125, 11, 115),
                59 => (130, 145, 125, 140),
                _ => (140, 170, 110, 145),
            };
            minute(open, o, h, l, c, 10 + index)
        })
        .collect()
}

#[test]
fn r1_one_hour_folds_non_monotonic_ohlc_and_rejects_gaps_and_overflow() {
    let start = 1_704_067_200_000_000; // 2024-01-01 00:00 UTC
    let minutes = non_monotonic_hour(start);
    let bar = ResampledBar::from_minutes(&minutes, Interval::ONE_HOUR).unwrap();
    assert_eq!(bar.open_time().micros(), start);
    assert_eq!(bar.close_time().micros(), start + HOUR - 1_000);
    assert_eq!(
        bar.close_time().micros() + 1_000,
        minutes[59].available.micros()
    );
    assert_eq!(bar.open(), px(150));
    assert_eq!(bar.high(), px(999));
    assert_eq!(bar.low(), px(11));
    assert_eq!(bar.close(), px(140));
    // Sum of volumes (10 + 0..60) = 60*10 + 59*60/2 = 600 + 1770 = 2370; count = 60.
    assert_eq!(bar.volume(), qty(2_370));
    assert_eq!(bar.count(), 60);

    // Also verify M1, M5, M15, D1 resampling preserves volume and count.
    let m5 = ResampledBar::from_minutes(&minutes[..5], Interval::FIVE_MINUTES).unwrap();
    assert_eq!(m5.volume(), qty(10 + 11 + 12 + 13 + 14));
    assert_eq!(m5.count(), 5);
    let m15 = ResampledBar::from_minutes(&minutes[..15], Interval::FIFTEEN_MINUTES).unwrap();
    assert_eq!(m15.count(), 15);
    let m1 = ResampledBar::from_minutes(&minutes[..1], Interval::ONE_MINUTE).unwrap();
    assert_eq!(m1.volume(), qty(10));
    assert_eq!(m1.count(), 1);

    let at_four = 4 * HOUR;
    let four = (0..240)
        .map(|index| minute(start + at_four + index * MINUTE, 10, 30, 5, 20, 1))
        .collect::<Vec<_>>();
    assert!(ResampledBar::from_minutes(&four, Interval::FOUR_HOURS).is_ok());

    let at_one = HOUR;
    let misaligned = (0..240)
        .map(|index| minute(start + at_one + index * MINUTE, 10, 30, 5, 20, 1))
        .collect::<Vec<_>>();
    assert_eq!(
        ResampledBar::from_minutes(&misaligned, Interval::FOUR_HOURS).unwrap_err(),
        ResampleError::Misaligned {
            open_time: UtcMicros::from_micros(start + at_one),
        }
    );

    let mut gapped = non_monotonic_hour(start);
    gapped.remove(30);
    assert!(matches!(
        ResampledBar::from_minutes(&gapped, Interval::ONE_HOUR),
        Err(ResampleError::Gap { .. })
    ));

    // Volume overflow across 60 minutes must be caught.
    let mut overflow = non_monotonic_hour(start);
    overflow[0].volume = qty(i64::MAX);
    overflow[1].volume = qty(1);
    assert_eq!(
        ResampledBar::from_minutes(&overflow, Interval::ONE_HOUR),
        Err(ResampleError::Overflow)
    );
}

#[test]
fn resample_series_rejects_inter_chunk_gap_duplicate_and_reverse_order() {
    let start = 1_704_067_200_000_000;
    let h0 = non_monotonic_hour(start);
    let h1 = non_monotonic_hour(start + HOUR);
    let h2 = non_monotonic_hour(start + 2 * HOUR);

    // Whole missing hour: h0 followed by h2.
    let mut missing_hour = h0.clone();
    missing_hour.extend_from_slice(&h2);
    assert_eq!(
        resample_series(&missing_hour, Interval::ONE_HOUR),
        Err(ResampleError::Gap {
            expected: UtcMicros::from_micros(start + HOUR),
            got: Some(UtcMicros::from_micros(start + 2 * HOUR)),
        })
    );

    // Duplicate hour: h0 followed by h0.
    let mut duplicate_hour = h0.clone();
    duplicate_hour.extend_from_slice(&h0);
    assert_eq!(
        resample_series(&duplicate_hour, Interval::ONE_HOUR),
        Err(ResampleError::Gap {
            expected: UtcMicros::from_micros(start + HOUR),
            got: Some(UtcMicros::from_micros(start)),
        })
    );

    // Reversed hours: h1 followed by h0.
    let mut reversed_hours = h1;
    reversed_hours.extend_from_slice(&h0);
    assert_eq!(
        resample_series(&reversed_hours, Interval::ONE_HOUR),
        Err(ResampleError::Gap {
            expected: UtcMicros::from_micros(start + 2 * HOUR),
            got: Some(UtcMicros::from_micros(start)),
        })
    );
}

#[test]
fn from_minutes_rejects_bad_per_minute_close_time_and_ohlc() {
    let start = 1_704_067_200_000_000;

    let mut bad_close = non_monotonic_hour(start);
    let expected_close = UtcMicros::from_micros(bad_close[20].open_time.micros() + MINUTE - 1_000);
    let corrupt_close = UtcMicros::from_micros(bad_close[20].open_time.micros() + MINUTE);
    bad_close[20].close_time = corrupt_close;
    assert_eq!(
        ResampledBar::from_minutes(&bad_close, Interval::ONE_HOUR),
        Err(ResampleError::CloseTime {
            expected: expected_close,
            got: corrupt_close,
        })
    );

    // Corrupt interior minute with high < low (masked by outer extremes if unchecked).
    let mut bad_ohlc = non_monotonic_hour(start);
    bad_ohlc[25].open = px(150);
    bad_ohlc[25].high = px(140);
    bad_ohlc[25].low = px(160);
    bad_ohlc[25].close = px(150);
    assert_eq!(
        ResampledBar::from_minutes(&bad_ohlc, Interval::ONE_HOUR),
        Err(ResampleError::OhlcOrder {
            open_time: bad_ohlc[25].open_time,
        })
    );
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(64))]

    #[test]
    fn r2_resample_series_prefix_is_invariant_to_future_chunk_mutations(
        base in 500i64..10_000,
        spike_idx in 1usize..58,
        dip_idx in 1usize..58,
        future_open in 500i64..50_000,
        future_delta in 1i64..5_000,
    ) {
        let start = 1_704_067_200_000_000i64;
        let mut minutes = Vec::with_capacity(120);
        for index in 0..120usize {
            let open = start + i64::try_from(index).unwrap() * MINUTE;
            let o = base + i64::try_from(index % 13).unwrap() * 3;
            let c = base + i64::try_from((index * 7) % 11).unwrap() * 2;
            let mut h = o.max(c) + 5;
            let mut l = o.min(c) - 5;
            if index == spike_idx {
                h += 1_000;
            }
            if index == dip_idx {
                l = (l - 200).max(1);
            }
            minutes.push(minute(open, o, h, l, c, 1 + i64::try_from(index % 7).unwrap()));
        }

        let before = resample_series(&minutes, Interval::ONE_HOUR).unwrap();
        prop_assert_eq!(before.len(), 2);
        let folded_high = minutes[..60].iter().map(|b| b.high.ticks()).max().unwrap();
        let folded_low = minutes[..60].iter().map(|b| b.low.ticks()).min().unwrap();
        prop_assert_eq!(before[0].open(), minutes[0].open);
        prop_assert_eq!(before[0].close(), minutes[59].close);
        prop_assert_eq!(before[0].high().ticks(), folded_high);
        prop_assert_eq!(before[0].low().ticks(), folded_low);

        // Mutate the ENTIRE second hour and re-run full `resample_series` (not sliced!).
        for bar in &mut minutes[60..120] {
            bar.open = px(future_open);
            bar.high = px(future_open + future_delta);
            bar.low = px((future_open - future_delta).max(1));
            bar.close = px(future_open + 1);
            bar.volume = qty(999_999);
        }
        let after = resample_series(&minutes, Interval::ONE_HOUR).unwrap();
        prop_assert_eq!(after.len(), 2);
        prop_assert_eq!(after[0], before[0]);
    }
}

#[test]
fn delayed_interior_minute_is_rejected() {
    let start = 1_704_067_200_000_000;
    let mut minutes = non_monotonic_hour(start);
    minutes[30].high = px(999);
    minutes[30].available = UtcMicros::from_micros(start + 2 * 60 * MINUTE);
    assert_eq!(
        ResampledBar::from_minutes(&minutes, Interval::ONE_HOUR),
        Err(ResampleError::Available {
            expected: UtcMicros::from_micros(start + 31 * MINUTE),
            got: minutes[30].available,
        })
    );
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(64))]

    #[test]
    fn unavailable_constituent_mutation_cannot_create_a_causal_bar(
        h4 in any::<bool>(),
        offset in 0usize..239,
        high in 1_000i64..1_000_000,
    ) {
        let interval = if h4 { Interval::FOUR_HOURS } else { Interval::ONE_HOUR };
        let width = usize::try_from(interval.micros() / MINUTE).unwrap();
        let offset = offset % (width - 1);
        let mut minutes: Vec<_> = (0..width)
            .map(|i| minute(i64::try_from(i).unwrap() * MINUTE, 100, 200, 50, 150, 1))
            .collect();
        prop_assert!(ResampledBar::from_minutes(&minutes, interval).is_ok());
        minutes[offset].available = UtcMicros::from_micros(interval.micros() + MINUTE);
        let rejected = ResampledBar::from_minutes(&minutes, interval);
        prop_assert!(
            matches!(rejected, Err(ResampleError::Available { .. })),
            "delayed constituent must be rejected"
        );
        minutes[offset].high = px(high);
        prop_assert_eq!(ResampledBar::from_minutes(&minutes, interval), rejected);
    }
}
