//! Scientific evaluation, statistical anti-overfitting gates, HAC factor
//! regression, and portfolio optimizers.
//!
//! Isolated inside `FloatAllowed` with zero `net` effect and zero money-ledger
//! ownership so accounting and execution crates remain strictly integer fixed-point.

#![forbid(unsafe_code)]

pub mod error;
pub mod factor_hac;
pub mod matrix;
pub mod metrics;
pub mod multiple_testing;
pub mod optimizer;
pub mod resampling;
pub mod strict_gate;

pub use error::EvalError;
pub use factor_hac::{fit_ols_hac, try_fit_ols_hac, FactorHacResult};
pub use metrics::{
    annualized_sharpe, calmar_ratio, daily_vs_monthly_sr_ratio, hhi, max_drawdown,
    return_ticks_to_f64, sortino_ratio, tail_corr_worst_pct, time_under_water_days,
};
pub use multiple_testing::{
    bh_fdr, cpcv_splits, cscv_pbo, dsr, norm_cdf, norm_inv_cdf, psr, sample_skew_kurtosis,
    CpcvSplit,
};
pub use optimizer::{
    erc_weights, hrp_weights, non_negative_qp, try_erc_weights, try_hrp_weights,
    try_non_negative_qp,
};
pub use resampling::{
    boot_mdd_quantiles, p7d_idio_perm, p7d_signal_perm, BootstrapRiskQuantiles, SplitMix64,
};
pub use strict_gate::{
    evaluate_strict_gate_v2, GateVerdict, RejectionReason, StrategyEvalInput, StrictGateConfig,
    StrictGateReport,
};
