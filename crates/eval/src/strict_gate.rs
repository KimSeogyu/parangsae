//! Fail-closed `StrictGateV2` institutional strategy acceptance evaluator.

/// Final strategy verdict.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum GateVerdict {
    Pass,
    Watch,
    Fail,
}

/// Machine-readable reason code for every failed sub-gate.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum RejectionReason {
    NonFiniteMetric(&'static str),
    InsufficientSample { got: usize, min: usize },
    SharpeBelowMin,
    DsrBelowMin,
    FdrAboveMax,
    PboAboveMax,
    HacAlphaTstatBelowMin,
    IdioVarShareBelowMin,
    SignalPermPvalAboveMax,
    IdioPermPvalAboveMax,
    BootMdd95AboveMax,
    Tuw95AboveMax,
    HhiAboveMax,
    TailCorrAboveMax,
    DailyVsMonthlySrAboveMax,
    CostStressInversion,
    ErrataViolation(&'static str),
}

/// Configurable institutional thresholds for `StrictGateV2`.
#[derive(Clone, Copy, Debug)]
pub struct StrictGateConfig {
    pub min_sample_days: usize,
    pub min_sharpe_ann: f64,
    pub min_dsr: f64,
    pub max_fdr_q: f64,
    pub max_pbo: f64,
    pub min_hac_tstat: f64,
    pub min_idio_var_share: f64,
    pub max_signal_perm_p: f64,
    pub max_idio_perm_p: f64,
    pub max_boot_mdd_95: f64,
    pub max_tuw_95_days: usize,
    pub max_hhi: f64,
    pub max_tail_corr_spy5: f64,
    pub max_daily_vs_monthly_sr: f64,
}

impl StrictGateConfig {
    pub const fn institutional_v2() -> Self {
        Self {
            min_sample_days: 756,
            min_sharpe_ann: 0.70,
            min_dsr: 0.95,
            max_fdr_q: 0.05,
            max_pbo: 0.25,
            min_hac_tstat: 2.0,
            min_idio_var_share: 0.50,
            max_signal_perm_p: 0.05,
            max_idio_perm_p: 0.05,
            max_boot_mdd_95: 0.25,
            max_tuw_95_days: 504,
            max_hhi: 0.35,
            max_tail_corr_spy5: 0.50,
            max_daily_vs_monthly_sr: 1.50,
        }
    }
}

/// Strategy evidence bundle checked atomically by `StrictGateV2`.
#[derive(Clone, Copy, Debug)]
pub struct StrategyEvalInput {
    pub sample_days: usize,
    pub sharpe_10bp: f64,
    pub sharpe_20bp: f64,
    pub dsr: f64,
    pub fdr_q: f64,
    pub pbo: f64,
    pub hac_alpha_tstat: f64,
    pub idio_var_share: f64,
    pub p7d_signal_perm: f64,
    pub p7d_idio: f64,
    pub boot_mdd_95: f64,
    pub tuw_95_days: usize,
    pub hhi: f64,
    pub tail_corr_spy5: f64,
    pub daily_vs_monthly_sr_ratio: f64,
    /// Errata V2: excess return over risk-free rate deducted.
    pub uses_excess_return_sharpe: bool,
    /// Errata V3: sample std (`n - 1`) used rather than population std (`n`).
    pub uses_sample_std: bool,
    /// Errata V4: non-overlapping or HAC-adjusted return horizon used.
    pub uses_hac_or_non_overlapping: bool,
}

/// Complete fail-closed evaluation report.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct StrictGateReport {
    pub verdict: GateVerdict,
    pub reasons: Vec<RejectionReason>,
}

/// Evaluates a strategy against all `StrictGateV2` sub-gates.
///
/// Any `NaN`/`Inf` metric, missing errata guard, or failed sub-gate fails closed.
pub fn evaluate_strict_gate_v2(
    cfg: &StrictGateConfig,
    input: &StrategyEvalInput,
) -> StrictGateReport {
    let mut reasons = Vec::new();

    let metrics: [(&'static str, f64); 13] = [
        ("sharpe_10bp", input.sharpe_10bp),
        ("sharpe_20bp", input.sharpe_20bp),
        ("dsr", input.dsr),
        ("fdr_q", input.fdr_q),
        ("pbo", input.pbo),
        ("hac_alpha_tstat", input.hac_alpha_tstat),
        ("idio_var_share", input.idio_var_share),
        ("p7d_signal_perm", input.p7d_signal_perm),
        ("p7d_idio", input.p7d_idio),
        ("boot_mdd_95", input.boot_mdd_95),
        ("hhi", input.hhi),
        ("tail_corr_spy5", input.tail_corr_spy5),
        ("daily_vs_monthly_sr_ratio", input.daily_vs_monthly_sr_ratio),
    ];
    for (name, val) in metrics {
        if !val.is_finite() {
            reasons.push(RejectionReason::NonFiniteMetric(name));
        }
    }

    if input.sample_days < cfg.min_sample_days {
        reasons.push(RejectionReason::InsufficientSample {
            got: input.sample_days,
            min: cfg.min_sample_days,
        });
    }
    if !input.uses_excess_return_sharpe {
        reasons.push(RejectionReason::ErrataViolation("V2_missing_rf_deduction"));
    }
    if !input.uses_sample_std {
        reasons.push(RejectionReason::ErrataViolation("V3_population_std"));
    }
    if !input.uses_hac_or_non_overlapping {
        reasons.push(RejectionReason::ErrataViolation("V4_unadjusted_overlap"));
    }

    if input.sharpe_10bp.is_finite() && input.sharpe_10bp < cfg.min_sharpe_ann {
        reasons.push(RejectionReason::SharpeBelowMin);
    }
    if input.sharpe_10bp.is_finite()
        && input.sharpe_20bp.is_finite()
        && input.sharpe_20bp > input.sharpe_10bp + 1e-9
    {
        reasons.push(RejectionReason::CostStressInversion);
    }
    if input.dsr.is_finite() && input.dsr < cfg.min_dsr {
        reasons.push(RejectionReason::DsrBelowMin);
    }
    if input.fdr_q.is_finite() && input.fdr_q > cfg.max_fdr_q {
        reasons.push(RejectionReason::FdrAboveMax);
    }
    if input.pbo.is_finite() && input.pbo > cfg.max_pbo {
        reasons.push(RejectionReason::PboAboveMax);
    }
    if input.hac_alpha_tstat.is_finite() && input.hac_alpha_tstat < cfg.min_hac_tstat {
        reasons.push(RejectionReason::HacAlphaTstatBelowMin);
    }
    if input.idio_var_share.is_finite() && input.idio_var_share < cfg.min_idio_var_share {
        reasons.push(RejectionReason::IdioVarShareBelowMin);
    }
    if input.p7d_signal_perm.is_finite() && input.p7d_signal_perm > cfg.max_signal_perm_p {
        reasons.push(RejectionReason::SignalPermPvalAboveMax);
    }
    if input.p7d_idio.is_finite() && input.p7d_idio > cfg.max_idio_perm_p {
        reasons.push(RejectionReason::IdioPermPvalAboveMax);
    }
    if input.boot_mdd_95.is_finite() && input.boot_mdd_95 > cfg.max_boot_mdd_95 {
        reasons.push(RejectionReason::BootMdd95AboveMax);
    }
    if input.tuw_95_days > cfg.max_tuw_95_days {
        reasons.push(RejectionReason::Tuw95AboveMax);
    }
    if input.hhi.is_finite() && input.hhi > cfg.max_hhi {
        reasons.push(RejectionReason::HhiAboveMax);
    }
    if input.tail_corr_spy5.is_finite() && input.tail_corr_spy5 > cfg.max_tail_corr_spy5 {
        reasons.push(RejectionReason::TailCorrAboveMax);
    }
    if input.daily_vs_monthly_sr_ratio.is_finite()
        && input.daily_vs_monthly_sr_ratio > cfg.max_daily_vs_monthly_sr
    {
        reasons.push(RejectionReason::DailyVsMonthlySrAboveMax);
    }

    let verdict = if reasons.is_empty() {
        GateVerdict::Pass
    } else if reasons.len() == 1
        && matches!(
            reasons[0],
            RejectionReason::DsrBelowMin | RejectionReason::PboAboveMax
        )
        && input.sharpe_10bp >= cfg.min_sharpe_ann
    {
        GateVerdict::Watch
    } else {
        GateVerdict::Fail
    };

    StrictGateReport { verdict, reasons }
}
