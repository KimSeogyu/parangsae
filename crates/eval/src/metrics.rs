//! Return/risk metrics with explicit annualization, excess return deduction,
//! and sample (`n - 1`) variance guards.

const SCALE: f64 = 100_000_000.0;

/// Converts integer `10^8`-scaled return ticks to `f64` decimals.
pub fn return_ticks_to_f64(ticks: &[i64]) -> Vec<f64> {
    ticks.iter().map(|&t| (t as f64) / SCALE).collect()
}

pub fn sample_mean(xs: &[f64]) -> f64 {
    if xs.is_empty() {
        return f64::NAN;
    }
    xs.iter().sum::<f64>() / (xs.len() as f64)
}

/// Sample variance with Bessel correction (`n - 1`). Returns `NaN` for `n < 2`.
pub fn sample_variance(xs: &[f64]) -> f64 {
    if xs.len() < 2 {
        return f64::NAN;
    }
    let m = sample_mean(xs);
    let ss: f64 = xs.iter().map(|&x| (x - m) * (x - m)).sum();
    ss / ((xs.len() - 1) as f64)
}

pub fn sample_std(xs: &[f64]) -> f64 {
    sample_variance(xs).sqrt()
}

/// Annualized Sharpe ratio using excess returns (`r - rf_daily`) and sample std (`n - 1`).
pub fn annualized_sharpe(returns: &[f64], rf_per_period: f64, annual_factor: f64) -> f64 {
    if returns.len() < 2 || !annual_factor.is_finite() || annual_factor <= 0.0 {
        return f64::NAN;
    }
    if returns.iter().any(|r| !r.is_finite()) || !rf_per_period.is_finite() {
        return f64::NAN;
    }
    let excess: Vec<f64> = returns.iter().map(|&r| r - rf_per_period).collect();
    let sd = sample_std(&excess);
    if !sd.is_finite() || sd <= 0.0 {
        return f64::NAN;
    }
    (sample_mean(&excess) / sd) * annual_factor.sqrt()
}

/// Annualized Sortino ratio using target-downside deviation (`min(r - rf, 0)`).
pub fn sortino_ratio(returns: &[f64], rf_per_period: f64, annual_factor: f64) -> f64 {
    if returns.len() < 2 || !annual_factor.is_finite() || annual_factor <= 0.0 {
        return f64::NAN;
    }
    let excess: Vec<f64> = returns.iter().map(|&r| r - rf_per_period).collect();
    let down_sq: f64 = excess
        .iter()
        .map(|&e| if e < 0.0 { e * e } else { 0.0 })
        .sum();
    let down_dev = (down_sq / (excess.len() as f64)).sqrt();
    if down_dev <= 0.0 {
        return f64::NAN;
    }
    (sample_mean(&excess) / down_dev) * annual_factor.sqrt()
}

/// Maximum drawdown as a positive fraction (`0.25` = `-25%` peak-to-trough).
pub fn max_drawdown(returns: &[f64]) -> f64 {
    if returns.is_empty() || returns.iter().any(|r| !r.is_finite()) {
        return f64::NAN;
    }
    let mut eq = 1.0;
    let mut peak = 1.0;
    let mut mdd = 0.0;
    for &r in returns {
        eq *= 1.0 + r;
        if eq <= 0.0 {
            return 1.0;
        }
        if eq > peak {
            peak = eq;
        }
        let dd = (peak - eq) / peak;
        if dd > mdd {
            mdd = dd;
        }
    }
    mdd
}

/// Longest consecutive drawdown duration in periods (Time-under-Water).
pub fn time_under_water_days(returns: &[f64]) -> usize {
    let mut eq = 1.0;
    let mut peak = 1.0;
    let mut cur = 0usize;
    let mut worst = 0usize;
    for &r in returns {
        eq *= 1.0 + r;
        if eq >= peak {
            peak = eq;
            cur = 0;
        } else {
            cur += 1;
            if cur > worst {
                worst = cur;
            }
        }
    }
    worst
}

fn compound_equity(returns: &[f64]) -> f64 {
    returns
        .iter()
        .try_fold(1.0, |eq, &r| {
            let next = eq * (1.0 + r);
            if next <= 0.0 {
                None
            } else {
                Some(next)
            }
        })
        .unwrap_or(0.0)
}

/// Calmar ratio = CAGR / MDD.
pub fn calmar_ratio(returns: &[f64], annual_factor: f64) -> f64 {
    if returns.is_empty() || annual_factor <= 0.0 {
        return f64::NAN;
    }
    let mdd = max_drawdown(returns);
    if !mdd.is_finite() || mdd <= 0.0 {
        return f64::NAN;
    }
    let eq = compound_equity(returns);
    if eq <= 0.0 {
        return f64::NEG_INFINITY;
    }
    let years = (returns.len() as f64) / annual_factor;
    if years <= 0.0 {
        return f64::NAN;
    }
    let cagr = eq.powf(1.0 / years) - 1.0;
    cagr / mdd
}

/// Herfindahl-Hirschman Index of gross weights (`sum((|w_i| / sum|w|)^2)` in `[1/N, 1]`).
pub fn hhi(weights: &[f64]) -> f64 {
    let total: f64 = weights.iter().map(|w| w.abs()).sum();
    if !total.is_finite() || total <= 0.0 {
        return f64::NAN;
    }
    weights
        .iter()
        .map(|w| {
            let s = w.abs() / total;
            s * s
        })
        .sum()
}

/// Pearson correlation between `strategy` and `benchmark`.
pub fn pearson_corr(x: &[f64], y: &[f64]) -> f64 {
    let n = x.len().min(y.len());
    if n < 2 {
        return f64::NAN;
    }
    let mx = sample_mean(&x[..n]);
    let my = sample_mean(&y[..n]);
    let mut num = 0.0;
    let mut dx2 = 0.0;
    let mut dy2 = 0.0;
    for i in 0..n {
        let dx = x[i] - mx;
        let dy = y[i] - my;
        num += dx * dy;
        dx2 += dx * dx;
        dy2 += dy * dy;
    }
    let den = (dx2 * dy2).sqrt();
    if den <= 0.0 || !den.is_finite() {
        return f64::NAN;
    }
    (num / den).clamp(-1.0, 1.0)
}

/// Correlation conditioned on the worst `tail_frac` (e.g. `0.05` = worst 5%) of benchmark days.
pub fn tail_corr_worst_pct(strategy: &[f64], benchmark: &[f64], tail_frac: f64) -> f64 {
    let n = strategy.len().min(benchmark.len());
    if n < 20 || tail_frac <= 0.0 || tail_frac >= 1.0 {
        return f64::NAN;
    }
    let mut idx: Vec<usize> = (0..n).collect();
    idx.sort_by(|&a, &b| benchmark[a].total_cmp(&benchmark[b]));
    let k = ((n as f64) * tail_frac).ceil().max(2.0) as usize;
    let k = k.min(n);
    let sx: Vec<f64> = idx[..k].iter().map(|&i| strategy[i]).collect();
    let sy: Vec<f64> = idx[..k].iter().map(|&i| benchmark[i]).collect();
    pearson_corr(&sx, &sy)
}

/// Ratio of daily annualized Sharpe to monthly (21-day block) annualized Sharpe.
/// Ratios far above `1.0` warn of daily autocorrelation / illiquidity smoothing.
pub fn daily_vs_monthly_sr_ratio(returns: &[f64], block_len: usize) -> f64 {
    if block_len < 2 || returns.len() < block_len * 3 {
        return f64::NAN;
    }
    let sr_d = annualized_sharpe(returns, 0.0, 252.0);
    let mut monthly = Vec::with_capacity(returns.len() / block_len);
    for chunk in returns.chunks_exact(block_len) {
        monthly.push(compound_equity(chunk) - 1.0);
    }
    let sr_m = annualized_sharpe(&monthly, 0.0, 252.0 / (block_len as f64));
    if !sr_d.is_finite() || !sr_m.is_finite() || sr_m.abs() < 1e-12 {
        return f64::NAN;
    }
    sr_d / sr_m
}
