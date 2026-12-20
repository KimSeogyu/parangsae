//! Exact f64 reference oracle beside integer Sharpe, drawdown, skew/kurtosis, and DSR.
//! The library crates deny `clippy::float_arithmetic`; this integration test validates
//! them against independent f64 math across realistic, adversarial, and boundary inputs.

use parangsae_backtest::{
    deflated_sharpe, max_drawdown, sharpe_of_return_ticks, sharpe_ticks, skew_kurt,
};
use parangsae_eval::{
    annualized_sharpe, dsr as eval_dsr, return_ticks_to_f64, sample_skew_kurtosis,
};
use parangsae_sim::{Cash, SimError};

const SCALE: f64 = 100_000_000.0;

fn reference_sharpe(levels: &[f64]) -> Option<(f64, f64)> {
    let returns: Vec<f64> = levels
        .windows(2)
        .map(|pair| (pair[1] - pair[0]) / pair[0])
        .collect();
    if returns.len() < 2 {
        return None;
    }
    let n = returns.len() as f64;
    let mean = returns.iter().sum::<f64>() / n;
    let variance = returns
        .iter()
        .map(|value| {
            let delta = value - mean;
            delta * delta
        })
        .sum::<f64>()
        / (n - 1.0);
    if variance == 0.0 {
        return None;
    }
    let daily = mean / variance.sqrt();
    Some((daily, daily * 365.0_f64.sqrt()))
}

fn reference_mdd(levels: &[f64]) -> f64 {
    let mut peak = f64::NEG_INFINITY;
    let mut worst = 0.0_f64;
    for &v in levels {
        if v > peak {
            peak = v;
        }
        if peak > 0.0 && v < peak {
            let dd = (peak - v) / peak;
            if dd > worst {
                worst = dd;
            }
        }
    }
    worst
}

#[test]
fn g9_integer_sharpe_matches_f64_across_toy_carry_negative_and_long_series() {
    let cases: Vec<(&str, Vec<f64>)> = vec![
        ("toy_4pt", vec![100.0, 110.0, 121.0, 121.0]),
        ("negative_sharpe", vec![100.0, 99.0, 97.5, 98.0, 95.0, 92.0]),
        // Realistic funding-carry curve: mostly +1..+4 bps/day, occasional flat days & -8 bps dips.
        ("realistic_carry_365d", {
            let mut v = vec![20_000.0];
            let mut eq = 20_000.0;
            for d in 0..365usize {
                let r = match d % 17 {
                    0 => -0.0008,
                    5 | 11 => 0.0,
                    3 | 9 => 0.0004,
                    _ => 0.0002,
                };
                eq *= 1.0 + r;
                v.push(eq);
            }
            v
        }),
        // 1,500-day multi-year series (stress-tests i128 sum-of-squares scaling).
        ("long_1500d", {
            let mut v = vec![50_000.0];
            let mut eq = 50_000.0;
            for d in 0..1_500usize {
                let r = if d % 29 == 0 {
                    -0.012
                } else if d % 5 == 0 {
                    0.0
                } else {
                    0.00035 + ((d % 7) as f64) * 0.00005
                };
                eq *= 1.0 + r;
                v.push(eq);
            }
            v
        }),
    ];

    for (label, levels) in cases {
        let ticks: Vec<i64> = levels.iter().map(|l| (l * SCALE).round() as i64).collect();
        let quant_levels: Vec<f64> = ticks.iter().map(|&t| (t as f64) / SCALE).collect();
        let (daily, annual) = sharpe_ticks(&ticks).unwrap_or_else(|e| panic!("{label}: {e:?}"));
        let (ref_d, ref_a) = reference_sharpe(&quant_levels).unwrap();
        let d_got = daily.unwrap().ticks() as f64 / SCALE;
        let a_got = annual.unwrap().ticks() as f64 / SCALE;
        assert!(
            (ref_d - d_got).abs() <= 1e-4,
            "{label} daily mismatch: ref={ref_d} got={d_got}"
        );
        assert!(
            (ref_a - a_got).abs() <= 2e-3,
            "{label} annual mismatch: ref={ref_a} got={a_got}"
        );

        let cash: Vec<Cash> = ticks.iter().copied().map(Cash).collect();
        let mdd = max_drawdown(&cash).unwrap().ticks() as f64 / SCALE;
        let ref_mdd = reference_mdd(&quant_levels);
        assert!(
            mdd + 1e-9 >= ref_mdd && (mdd - ref_mdd).abs() <= 1e-6,
            "{label} mdd must not understate: ref={ref_mdd} got={mdd}"
        );
    }
}

#[test]
fn sharpe_ticks_rejects_insolvent_negative_and_zero_equity_without_sign_flip() {
    let unit = 100_000_000i64;
    assert_eq!(
        sharpe_ticks(&[100 * unit, -100 * unit, -200 * unit, -400 * unit]),
        Err(SimError::Negative)
    );
    assert_eq!(
        sharpe_ticks(&[100 * unit, 0, 50 * unit]),
        Err(SimError::Negative)
    );
}

#[test]
fn sharpe_ticks_returns_none_for_constant_or_singleton_equity() {
    let unit = 100_000_000i64;
    assert_eq!(sharpe_ticks(&[100 * unit]).unwrap(), (None, None));
    assert_eq!(
        sharpe_ticks(&[100 * unit, 100 * unit]).unwrap(),
        (None, None)
    );
    assert_eq!(
        sharpe_ticks(&[100 * unit, 100 * unit, 100 * unit, 100 * unit]).unwrap(),
        (None, None)
    );
}

#[test]
fn backtest_integer_stats_match_eval_f64_parity() {
    let returns_ticks: Vec<i64> = (0..120i64)
        .map(|i| match i % 11 {
            0 => -180_000,
            3 | 7 => 260_000,
            5 => 0,
            _ => 95_000 + (i % 5) * 15_000,
        })
        .collect();
    let returns_f64 = return_ticks_to_f64(&returns_ticks);

    let (int_daily, int_ann) = sharpe_of_return_ticks(&returns_ticks).unwrap();
    let sr_daily_int = int_daily.unwrap().ticks() as f64 / SCALE;
    let sr_ann_int = int_ann.unwrap().ticks() as f64 / SCALE;
    let sr_ann_f64 = annualized_sharpe(&returns_f64, 0.0, 365.0);
    assert!(
        (sr_ann_int - sr_ann_f64).abs() <= 5e-3,
        "sharpe parity: int={sr_ann_int} f64={sr_ann_f64}"
    );

    let (skew_t, kurt_t) = skew_kurt(&returns_ticks).unwrap().unwrap();
    let skew_int = skew_t as f64 / SCALE;
    let kurt_int = kurt_t as f64 / SCALE;
    let (skew_f64, kurt_f64) = sample_skew_kurtosis(&returns_f64);
    assert!(
        (skew_int - skew_f64).abs() <= 1e-4,
        "skew parity: int={skew_int} f64={skew_f64}"
    );
    assert!(
        (kurt_int - kurt_f64).abs() <= 1e-4,
        "kurt parity: int={kurt_int} f64={kurt_f64}"
    );

    // Cross-trial variance = 0.25 annual^2 (matches 0.25 / 365 daily^2).
    let var_ann_ticks = 25_000_000i64;
    let dsr_int = deflated_sharpe(
        int_ann.unwrap().ticks(),
        20,
        var_ann_ticks,
        returns_ticks.len() as u64,
        skew_t,
        kurt_t,
    )
    .unwrap()
    .unwrap() as f64
        / SCALE;
    let dsr_f64 = eval_dsr(
        sr_daily_int,
        0.25 / 365.0,
        returns_ticks.len(),
        20,
        skew_f64,
        kurt_f64,
    );
    assert!(
        (dsr_int - dsr_f64).abs() <= 5e-2,
        "dsr parity: int={dsr_int} f64={dsr_f64}"
    );
}
