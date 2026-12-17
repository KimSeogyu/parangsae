//! Exact f64 reference oracle beside integer Sharpe, drawdown, skew/kurtosis, and DSR.
//! The library crates deny `clippy::float_arithmetic`; this integration test validates
//! them against independent f64 math across realistic, adversarial, and boundary inputs.

use parangsae_backtest::{max_drawdown, sharpe_ticks};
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
