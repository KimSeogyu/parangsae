//! General K-factor OLS regression with Newey-West HAC Bartlett Sandwich
//! standard errors and idiosyncratic variance share (`% Idio Var = 1 - R^2`).

use crate::error::EvalError;
use crate::matrix::{invert_matrix, mat_vec_mul};
use crate::multiple_testing::norm_cdf;

/// Output of a K-factor OLS + Newey-West HAC regression with intercept.
#[derive(Clone, Debug)]
pub struct FactorHacResult {
    pub alpha_per_period: f64,
    pub alpha_annualized: f64,
    pub betas: Vec<f64>,
    pub naive_alpha_se: f64,
    pub hac_alpha_se: f64,
    pub hac_alpha_tstat: f64,
    pub hac_alpha_pvalue: f64,
    pub r_squared: f64,
    pub idio_var_share: f64,
    pub residuals: Vec<f64>,
}

/// Fail-closed variant of [`fit_ols_hac`] returning a typed [`EvalError`].
pub fn try_fit_ols_hac(
    y: &[f64],
    factors: &[Vec<f64>],
    max_lag: usize,
    annual_factor: f64,
) -> Result<FactorHacResult, EvalError> {
    let n = y.len();
    if n < 5 {
        return Err(EvalError::InsufficientData);
    }
    if factors.len() != n {
        return Err(EvalError::DimensionMismatch);
    }
    let k = factors.first().map_or(0, Vec::len);
    if factors.iter().any(|row| row.len() != k) {
        return Err(EvalError::DimensionMismatch);
    }
    if !annual_factor.is_finite() || annual_factor <= 0.0 {
        return Err(EvalError::InvalidConfig);
    }
    if y.iter().any(|v| !v.is_finite()) || factors.iter().flatten().any(|v| !v.is_finite()) {
        return Err(EvalError::NonFiniteInput);
    }
    if n <= k + 1 {
        return Err(EvalError::InsufficientData);
    }
    fit_ols_hac(y, factors, max_lag, annual_factor).ok_or(EvalError::SingularMatrix)
}

/// Fits `y_t = alpha + sum_k beta_k * factors[t][k] + eps_t` via OLS with
/// Newey-West HAC Bartlett Sandwich variance estimator at lag `max_lag`.
pub fn fit_ols_hac(
    y: &[f64],
    factors: &[Vec<f64>],
    max_lag: usize,
    annual_factor: f64,
) -> Option<FactorHacResult> {
    let n = y.len();
    if n < 5 || factors.len() != n {
        return None;
    }
    let k = factors.first().map_or(0, Vec::len);
    if factors.iter().any(|row| row.len() != k) {
        return None;
    }
    let p = k + 1; // intercept + K factors
    if n <= p {
        return None;
    }
    if y.iter().any(|v| !v.is_finite()) || factors.iter().flatten().any(|v| !v.is_finite()) {
        return None;
    }

    // Build design matrix X = [1, factors...]
    let mut x = Vec::with_capacity(n);
    for row in factors {
        let mut xr = Vec::with_capacity(p);
        xr.push(1.0);
        xr.extend_from_slice(row);
        x.push(xr);
    }

    // Compute X'X and X'y
    let mut xtx = vec![vec![0.0; p]; p];
    let mut xty = vec![0.0; p];
    for t in 0..n {
        for i in 0..p {
            xty[i] += x[t][i] * y[t];
            for j in 0..p {
                xtx[i][j] += x[t][i] * x[t][j];
            }
        }
    }
    let xtx_inv = invert_matrix(&xtx)?;

    // beta = (X'X)^-1 X'y
    let coef = mat_vec_mul(&xtx_inv, &xty);

    // Residuals, TSS, RSS, R^2, % Idio Var
    let y_mean = y.iter().sum::<f64>() / (n as f64);
    let mut tss = 0.0;
    let mut rss = 0.0;
    let mut residuals = Vec::with_capacity(n);
    for t in 0..n {
        let pred: f64 = (0..p).map(|j| x[t][j] * coef[j]).sum();
        let e = y[t] - pred;
        residuals.push(e);
        rss += e * e;
        let dy = y[t] - y_mean;
        tss += dy * dy;
    }
    if tss <= 0.0 {
        return None;
    }
    let r_squared = (1.0 - rss / tss).clamp(0.0, 1.0);
    let idio_var_share = 1.0 - r_squared;

    // Naive homoskedastic OLS SE for intercept
    let sigma2 = rss / ((n - p) as f64);
    let naive_alpha_se = (sigma2 * xtx_inv[0][0]).max(0.0).sqrt();

    // Newey-West HAC meat matrix S = Gamma_0 + sum_{l=1..L} w_l * (Gamma_l + Gamma_l')
    let mut s = vec![vec![0.0; p]; p];
    for t in 0..n {
        let e2 = residuals[t] * residuals[t];
        for i in 0..p {
            for j in 0..p {
                s[i][j] += e2 * x[t][i] * x[t][j];
            }
        }
    }
    let l_eff = max_lag.min(n - 1);
    for lag in 1..=l_eff {
        let weight = 1.0 - (lag as f64) / ((l_eff + 1) as f64);
        for t in lag..n {
            let ee = residuals[t] * residuals[t - lag];
            for i in 0..p {
                for j in 0..p {
                    let cross = x[t][i] * x[t - lag][j] + x[t - lag][i] * x[t][j];
                    s[i][j] += weight * ee * cross;
                }
            }
        }
    }

    // Sandwich variance: V = (X'X)^-1 * S * (X'X)^-1
    let mut tmp = vec![vec![0.0; p]; p];
    for i in 0..p {
        for j in 0..p {
            for m in 0..p {
                tmp[i][j] += xtx_inv[i][m] * s[m][j];
            }
        }
    }
    let mut v00 = 0.0;
    for m in 0..p {
        v00 += tmp[0][m] * xtx_inv[m][0];
    }
    let hac_alpha_se = v00.max(0.0).sqrt();
    let alpha_per_period = coef[0];
    let hac_alpha_tstat = if hac_alpha_se > 1e-15 {
        alpha_per_period / hac_alpha_se
    } else {
        0.0
    };
    let hac_alpha_pvalue = 2.0 * (1.0 - norm_cdf(hac_alpha_tstat.abs()));

    Some(FactorHacResult {
        alpha_per_period,
        alpha_annualized: alpha_per_period * annual_factor,
        betas: coef[1..].to_vec(),
        naive_alpha_se,
        hac_alpha_se,
        hac_alpha_tstat,
        hac_alpha_pvalue,
        r_squared,
        idio_var_share,
        residuals,
    })
}
