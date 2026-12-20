//! Multiple-testing defenses: PSR, DSR, Benjamini-Hochberg FDR, CSCV PBO, and CPCV.

use crate::metrics::{annualized_sharpe, sample_mean};

const EULER_GAMMA: f64 = 0.577_215_664_901_532_9;
const SQRT_2: f64 = std::f64::consts::SQRT_2;

/// Standard normal CDF via Abramowitz & Stegun 7.1.26 (`|err| < 1.5e-7`).
pub fn norm_cdf(x: f64) -> f64 {
    if !x.is_finite() {
        return if x.is_sign_positive() { 1.0 } else { 0.0 };
    }
    let z = x / SQRT_2;
    let sign = if z < 0.0 { -1.0 } else { 1.0 };
    let a = z.abs();
    let t = 1.0 / (1.0 + 0.327_591_1 * a);
    let poly = ((((1.061_405_429 * t - 1.453_152_027) * t + 1.421_413_741) * t - 0.284_496_736)
        * t
        + 0.254_829_592)
        * t;
    let erf = sign * (1.0 - poly * (-a * a).exp());
    0.5 * (1.0 + erf)
}

/// Inverse standard normal CDF via bisection against [`norm_cdf`].
pub fn norm_inv_cdf(p: f64) -> f64 {
    if !p.is_finite() || p <= 0.0 || p >= 1.0 {
        return f64::NAN;
    }
    let mut lo = -10.0;
    let mut hi = 10.0;
    for _ in 0..80 {
        let mid = 0.5 * (lo + hi);
        if norm_cdf(mid) < p {
            lo = mid;
        } else {
            hi = mid;
        }
    }
    0.5 * (lo + hi)
}

/// Skewness and raw (non-excess) kurtosis (`normal -> skew=0, kurt=3`).
///
/// Uses consistent plug-in central moments `m_k / m_2^(k/2)` matching
/// Bailey & Lopez de Prado's PSR/DSR formula and `parangsae_backtest::skew_kurt`.
pub fn sample_skew_kurtosis(xs: &[f64]) -> (f64, f64) {
    if xs.len() < 4 {
        return (0.0, 3.0);
    }
    let m = sample_mean(xs);
    let n = xs.len() as f64;
    let m2 = xs.iter().map(|&x| (x - m) * (x - m)).sum::<f64>() / n;
    if !m2.is_finite() || m2 <= 0.0 {
        return (0.0, 3.0);
    }
    let sd = m2.sqrt();
    let mut m3 = 0.0;
    let mut m4 = 0.0;
    for &x in xs {
        let z = (x - m) / sd;
        let z2 = z * z;
        m3 += z2 * z;
        m4 += z2 * z2;
    }
    (m3 / n, m4 / n)
}

/// Probabilistic Sharpe Ratio (Lopez de Prado, non-annualized `sr` and `sr_benchmark`).
pub fn psr(sr: f64, sr_benchmark: f64, n: usize, skew: f64, raw_kurtosis: f64) -> f64 {
    if n < 2 || !sr.is_finite() || !sr_benchmark.is_finite() {
        return f64::NAN;
    }
    let denom_sq = 1.0 - skew * sr + ((raw_kurtosis - 1.0) / 4.0) * sr * sr;
    if !denom_sq.is_finite() || denom_sq <= 0.0 {
        return f64::NAN;
    }
    let z = ((sr - sr_benchmark) * ((n - 1) as f64).sqrt()) / denom_sq.sqrt();
    norm_cdf(z)
}

/// Deflated Sharpe Ratio using `n_trials` and cross-sectional Sharpe variance `sr_var_daily`.
pub fn dsr(
    sr_daily: f64,
    sr_var_daily: f64,
    n_obs: usize,
    n_trials: usize,
    skew: f64,
    raw_kurtosis: f64,
) -> f64 {
    if n_trials < 2 || !sr_var_daily.is_finite() || sr_var_daily <= 0.0 {
        return psr(sr_daily, 0.0, n_obs, skew, raw_kurtosis);
    }
    let nf = n_trials as f64;
    let z1 = norm_inv_cdf(1.0 - 1.0 / nf);
    let z2 = norm_inv_cdf(1.0 - 1.0 / (nf * std::f64::consts::E));
    let expected_max_sr = sr_var_daily.sqrt() * ((1.0 - EULER_GAMMA) * z1 + EULER_GAMMA * z2);
    psr(sr_daily, expected_max_sr, n_obs, skew, raw_kurtosis)
}

/// Benjamini-Hochberg step-up FDR q-values aligned to input order.
pub fn bh_fdr(p_values: &[f64]) -> Vec<f64> {
    let m = p_values.len();
    if m == 0 {
        return Vec::new();
    }
    let mut order: Vec<usize> = (0..m).collect();
    order.sort_by(|&a, &b| p_values[a].total_cmp(&p_values[b]));

    let mut q_sorted = vec![1.0; m];
    let mut running_min = 1.0;
    for rank_rev in (0..m).rev() {
        let p = p_values[order[rank_rev]];
        let raw_q = if p.is_finite() {
            (p * (m as f64)) / ((rank_rev + 1) as f64)
        } else {
            1.0
        };
        if raw_q < running_min {
            running_min = raw_q;
        }
        q_sorted[rank_rev] = running_min.clamp(0.0, 1.0);
    }
    let mut out = vec![1.0; m];
    for (rank, &orig_idx) in order.iter().enumerate() {
        out[orig_idx] = q_sorted[rank];
    }
    out
}

fn combinations(n: usize, k: usize) -> Vec<Vec<usize>> {
    let mut out = Vec::new();
    let mut cur = Vec::with_capacity(k);
    fn dfs(start: usize, n: usize, k: usize, cur: &mut Vec<usize>, out: &mut Vec<Vec<usize>>) {
        if cur.len() == k {
            out.push(cur.clone());
            return;
        }
        let need = k - cur.len();
        if n - start < need {
            return;
        }
        for i in start..=(n - need) {
            cur.push(i);
            dfs(i + 1, n, k, cur, out);
            cur.pop();
        }
    }
    dfs(0, n, k, &mut cur, &mut out);
    out
}

/// Combinatorially Symmetric Cross-Validation Probability of Backtest Overfitting (PBO).
///
/// `matrix` is `[strategy_idx][time_idx]`. `n_blocks` must be even and `>= 4`.
pub fn cscv_pbo(matrix: &[Vec<f64>], n_blocks: usize) -> f64 {
    let m = matrix.len();
    if m < 2 || n_blocks < 4 || !n_blocks.is_multiple_of(2) {
        return f64::NAN;
    }
    let t = matrix.iter().map(Vec::len).min().unwrap_or(0);
    let block_len = t / n_blocks;
    if block_len < 2 {
        return f64::NAN;
    }
    let half = n_blocks / 2;
    let combos = combinations(n_blocks, half);
    let mut overfit = 0usize;
    let mut total = 0usize;

    for is_blocks in &combos {
        let mut is_flag = vec![false; n_blocks];
        for &b in is_blocks {
            is_flag[b] = true;
        }
        let mut is_sr = vec![f64::NEG_INFINITY; m];
        let mut oos_sr = vec![f64::NEG_INFINITY; m];

        for (s, row) in matrix.iter().enumerate() {
            let mut is_r = Vec::with_capacity(half * block_len);
            let mut oos_r = Vec::with_capacity(half * block_len);
            for (b, &in_is) in is_flag.iter().enumerate() {
                let start = b * block_len;
                let end = start + block_len;
                if in_is {
                    is_r.extend_from_slice(&row[start..end]);
                } else {
                    oos_r.extend_from_slice(&row[start..end]);
                }
            }
            is_sr[s] = annualized_sharpe(&is_r, 0.0, 252.0);
            oos_sr[s] = annualized_sharpe(&oos_r, 0.0, 252.0);
        }

        let (best_idx, _) = is_sr
            .iter()
            .enumerate()
            .max_by(|a, b| a.1.total_cmp(b.1))
            .unwrap_or((0, &f64::NEG_INFINITY));
        let best_oos = oos_sr[best_idx];
        if !best_oos.is_finite() {
            continue;
        }
        let rank_le = oos_sr.iter().filter(|&&v| v <= best_oos).count();
        let omega = (rank_le as f64) / ((m + 1) as f64);
        if omega <= 0.5 {
            overfit += 1;
        }
        total += 1;
    }

    if total == 0 {
        f64::NAN
    } else {
        (overfit as f64) / (total as f64)
    }
}

/// One Combinatorial Purged Cross-Validation split with purge & embargo gaps.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CpcvSplit {
    pub train_indices: Vec<usize>,
    pub test_indices: Vec<usize>,
}

/// Generates CPCV `(train, test)` splits purging `purge_len` bars before test blocks
/// and embargoing `embargo_len` bars after test blocks.
pub fn cpcv_splits(
    n_obs: usize,
    n_groups: usize,
    k_test: usize,
    purge_len: usize,
    embargo_len: usize,
) -> Vec<CpcvSplit> {
    if n_obs == 0 || n_groups < 2 || k_test == 0 || k_test >= n_groups {
        return Vec::new();
    }
    let group_size = n_obs / n_groups;
    if group_size == 0 {
        return Vec::new();
    }
    let combos = combinations(n_groups, k_test);
    let mut splits = Vec::with_capacity(combos.len());

    for test_groups in combos {
        let mut is_test = vec![false; n_obs];
        let mut is_excluded = vec![false; n_obs];
        for &g in &test_groups {
            let start = g * group_size;
            let end = if g + 1 == n_groups {
                n_obs
            } else {
                start + group_size
            };
            for i in start..end {
                is_test[i] = true;
                is_excluded[i] = true;
            }
            let p_start = start.saturating_sub(purge_len);
            for flag in &mut is_excluded[p_start..start] {
                *flag = true;
            }
            let e_end = (end + embargo_len).min(n_obs);
            for flag in &mut is_excluded[end..e_end] {
                *flag = true;
            }
        }
        let test_indices: Vec<usize> = (0..n_obs).filter(|&i| is_test[i]).collect();
        let train_indices: Vec<usize> = (0..n_obs).filter(|&i| !is_excluded[i]).collect();
        splits.push(CpcvSplit {
            train_indices,
            test_indices,
        });
    }
    splits
}
