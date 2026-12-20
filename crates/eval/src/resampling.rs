//! Deterministic resampling tests: beta-immune circular signal permutation
//! (`P7dSignalPerm`), idiosyncratic residual permutation (`P7dIdio`), and
//! stationary block bootstrap risk quantiles (`BootMDD90/95`, `TuW95`).

use crate::factor_hac::fit_ols_hac;
use crate::metrics::{max_drawdown, time_under_water_days};

/// Fast deterministic SplitMix64 PRNG (zero external dependencies).
#[derive(Clone, Copy, Debug)]
pub struct SplitMix64 {
    state: u64,
}

impl SplitMix64 {
    pub const fn new(seed: u64) -> Self {
        Self { state: seed }
    }

    pub fn next_u64(&mut self) -> u64 {
        self.state = self.state.wrapping_add(0x9e37_79b9_7f4a_7c15);
        let mut z = self.state;
        z = (z ^ (z >> 30)).wrapping_mul(0xbf58_476d_1ce4_e5b9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94d0_49bb_1331_11eb);
        z ^ (z >> 31)
    }

    pub fn next_f64(&mut self) -> f64 {
        ((self.next_u64() >> 11) as f64) / ((1u64 << 53) as f64)
    }

    pub fn gen_range_usize(&mut self, bound: usize) -> usize {
        if bound <= 1 {
            return 0;
        }
        (self.next_u64() as usize) % bound
    }
}

/// Beta-immune circular signal-shift permutation p-value (`P7dSignalPerm`).
///
/// Shifts `signals` circularly relative to `asset_returns` by random offsets
/// outside `[-min_shift, +min_shift]`, computing mean `signal * return`.
pub fn p7d_signal_perm(
    signals: &[f64],
    asset_returns: &[f64],
    n_perms: usize,
    min_shift: usize,
    seed: u64,
) -> f64 {
    let n = signals.len().min(asset_returns.len());
    if n < 10 || n_perms == 0 {
        return 1.0;
    }
    let obs: f64 = (0..n).map(|i| signals[i] * asset_returns[i]).sum::<f64>() / (n as f64);
    let mut rng = SplitMix64::new(seed);
    let shift_span = n.saturating_sub(2 * min_shift).max(1);
    let mut ge_count = 0usize;
    for _ in 0..n_perms {
        let shift = min_shift + rng.gen_range_usize(shift_span);
        let perm_mean: f64 = (0..n)
            .map(|i| signals[(i + shift) % n] * asset_returns[i])
            .sum::<f64>()
            / (n as f64);
        if perm_mean >= obs {
            ge_count += 1;
        }
    }
    ((ge_count + 1) as f64) / ((n_perms + 1) as f64)
}

/// Idiosyncratic residual sign-flip permutation p-value (`P7dIdio`).
///
/// Regresses `strategy_returns` on `factors`, then tests whether the observed
/// alpha exceeds sign-flipped residual alpha. Pure benchmark beta yields `alpha ~ 0`
/// and fails (`p ~ 0.50`).
pub fn p7d_idio_perm(
    strategy_returns: &[f64],
    factors: &[Vec<f64>],
    n_perms: usize,
    seed: u64,
) -> f64 {
    let Some(fit) = fit_ols_hac(strategy_returns, factors, 5, 252.0) else {
        return 1.0;
    };
    let n = fit.residuals.len();
    if n < 10 || n_perms == 0 {
        return 1.0;
    }
    let obs_alpha = fit.alpha_per_period;
    let mut rng = SplitMix64::new(seed);
    let mut ge_count = 0usize;
    for _ in 0..n_perms {
        let mut sum = 0.0;
        for &e in &fit.residuals {
            let centered = e;
            let sign = if (rng.next_u64() & 1) == 0 { 1.0 } else { -1.0 };
            sum += sign * (obs_alpha + centered);
        }
        if (sum / (n as f64)) >= obs_alpha {
            ge_count += 1;
        }
    }
    ((ge_count + 1) as f64) / ((n_perms + 1) as f64)
}

/// Stationary block bootstrap drawdown and time-under-water quantiles.
#[derive(Clone, Copy, Debug)]
pub struct BootstrapRiskQuantiles {
    pub boot_mdd_90: f64,
    pub boot_mdd_95: f64,
    pub tuw_95_days: usize,
}

fn quantile_f64(sorted: &[f64], q: f64) -> f64 {
    if sorted.is_empty() {
        return f64::NAN;
    }
    let pos = (q * ((sorted.len() - 1) as f64)).round() as usize;
    sorted[pos.min(sorted.len() - 1)]
}

/// Politis-Romano stationary block bootstrap over `returns` with mean block length `avg_block_len`.
pub fn boot_mdd_quantiles(
    returns: &[f64],
    n_sims: usize,
    avg_block_len: f64,
    seed: u64,
) -> BootstrapRiskQuantiles {
    let n = returns.len();
    if n < 5 || n_sims == 0 || avg_block_len < 1.0 {
        return BootstrapRiskQuantiles {
            boot_mdd_90: f64::NAN,
            boot_mdd_95: f64::NAN,
            tuw_95_days: usize::MAX,
        };
    }
    let p_restart = 1.0 / avg_block_len;
    let mut rng = SplitMix64::new(seed);
    let mut mdds = Vec::with_capacity(n_sims);
    let mut tuws = Vec::with_capacity(n_sims);
    let mut sample = Vec::with_capacity(n);

    for _ in 0..n_sims {
        sample.clear();
        let mut idx = rng.gen_range_usize(n);
        for _ in 0..n {
            sample.push(returns[idx]);
            if rng.next_f64() < p_restart {
                idx = rng.gen_range_usize(n);
            } else {
                idx = (idx + 1) % n;
            }
        }
        mdds.push(max_drawdown(&sample));
        tuws.push(time_under_water_days(&sample));
    }
    mdds.sort_by(|a, b| a.total_cmp(b));
    tuws.sort_unstable();
    let tuw_pos = (0.95 * ((tuws.len() - 1) as f64)).round() as usize;
    BootstrapRiskQuantiles {
        boot_mdd_90: quantile_f64(&mdds, 0.90),
        boot_mdd_95: quantile_f64(&mdds, 0.95),
        tuw_95_days: tuws[tuw_pos.min(tuws.len() - 1)],
    }
}
