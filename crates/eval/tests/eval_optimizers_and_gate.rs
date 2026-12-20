use parangsae_eval::{
    erc_weights, evaluate_strict_gate_v2, hrp_weights, non_negative_qp, try_erc_weights,
    try_fit_ols_hac, try_hrp_weights, try_non_negative_qp, EvalError, GateVerdict, RejectionReason,
    StrategyEvalInput, StrictGateConfig,
};

fn passing_input() -> StrategyEvalInput {
    StrategyEvalInput {
        sample_days: 1_260,
        sharpe_10bp: 1.25,
        sharpe_20bp: 1.05,
        dsr: 0.98,
        fdr_q: 0.01,
        pbo: 0.10,
        hac_alpha_tstat: 2.8,
        idio_var_share: 0.78,
        p7d_signal_perm: 0.01,
        p7d_idio: 0.01,
        boot_mdd_95: 0.14,
        tuw_95_days: 180,
        hhi: 0.18,
        tail_corr_spy5: 0.15,
        daily_vs_monthly_sr_ratio: 1.05,
        uses_excess_return_sharpe: true,
        uses_sample_std: true,
        uses_hac_or_non_overlapping: true,
    }
}

#[test]
fn ev11_erc_equalizes_risk_contributions() {
    let cov = vec![
        vec![0.04, 0.005, 0.002],
        vec![0.005, 0.01, 0.001],
        vec![0.002, 0.001, 0.0025],
    ];
    let w = erc_weights(&cov, 1_000, 1e-8);
    let sum: f64 = w.iter().sum();
    assert!((sum - 1.0).abs() < 1e-9);
    // Low-vol asset 2 must get highest weight.
    assert!(w[2] > w[1] && w[1] > w[0]);

    let mut mrc = [0.0; 3];
    let mut pv = 0.0;
    for i in 0..3 {
        for j in 0..3 {
            mrc[i] += cov[i][j] * w[j];
        }
        pv += w[i] * mrc[i];
    }
    for i in 0..3 {
        let rc_share = (w[i] * mrc[i]) / pv;
        assert!((rc_share - 1.0 / 3.0).abs() < 1e-5, "rc_share={rc_share}");
    }
}

#[test]
fn ev12_hrp_downweights_correlated_duplicate_pair() {
    // Assets 0 and 1 are nearly identical (corr=0.95); asset 2 is orthogonal.
    let cov = vec![
        vec![0.04, 0.038, 0.0],
        vec![0.038, 0.04, 0.0],
        vec![0.0, 0.0, 0.04],
    ];
    let w = hrp_weights(&cov);
    let sum: f64 = w.iter().sum();
    assert!((sum - 1.0).abs() < 1e-9);
    assert!(w[2] > w[0] && w[2] > w[1]);
}

#[test]
fn ev13_non_negative_qp_stays_on_probability_simplex() {
    let cov = vec![
        vec![0.04, 0.01, 0.0],
        vec![0.01, 0.02, 0.005],
        vec![0.0, 0.005, 0.09],
    ];
    let mu = vec![0.08, 0.06, -0.02];
    let w = non_negative_qp(&cov, &mu, 0.5, 500);
    let sum: f64 = w.iter().sum();
    assert!((sum - 1.0).abs() < 1e-9);
    assert!(w.iter().all(|&wi| wi >= 0.0));
    assert!(w[2] < w[1]);
}

#[test]
fn ev14_strict_gate_v2_passes_clean_strategy() {
    let rep = evaluate_strict_gate_v2(&StrictGateConfig::institutional_v2(), &passing_input());
    assert_eq!(rep.verdict, GateVerdict::Pass);
    assert!(rep.reasons.is_empty());
}

#[test]
fn ev15_strict_gate_v2_fails_closed_on_nan_and_inf() {
    let mut bad = passing_input();
    bad.dsr = f64::NAN;
    let rep = evaluate_strict_gate_v2(&StrictGateConfig::institutional_v2(), &bad);
    assert_eq!(rep.verdict, GateVerdict::Fail);
    assert!(rep
        .reasons
        .contains(&RejectionReason::NonFiniteMetric("dsr")));

    let mut bad_inf = passing_input();
    bad_inf.sharpe_10bp = f64::INFINITY;
    let rep2 = evaluate_strict_gate_v2(&StrictGateConfig::institutional_v2(), &bad_inf);
    assert_eq!(rep2.verdict, GateVerdict::Fail);
    assert!(rep2
        .reasons
        .contains(&RejectionReason::NonFiniteMetric("sharpe_10bp")));
}

#[test]
fn ev16_strict_gate_v2_catches_cost_stress_inversion_and_errata() {
    let mut bad = passing_input();
    bad.sharpe_20bp = 1.50; // higher cost gave higher SR -> impossible!
    bad.uses_excess_return_sharpe = false;
    bad.uses_sample_std = false;
    bad.uses_hac_or_non_overlapping = false;
    let rep = evaluate_strict_gate_v2(&StrictGateConfig::institutional_v2(), &bad);
    assert_eq!(rep.verdict, GateVerdict::Fail);
    assert!(rep.reasons.contains(&RejectionReason::CostStressInversion));
    assert!(rep
        .reasons
        .contains(&RejectionReason::ErrataViolation("V2_missing_rf_deduction")));
    assert!(rep
        .reasons
        .contains(&RejectionReason::ErrataViolation("V3_population_std")));
    assert!(rep
        .reasons
        .contains(&RejectionReason::ErrataViolation("V4_unadjusted_overlap")));
}

#[test]
fn ev17_strict_gate_v2_classifies_borderline_dsr_as_watch() {
    let mut borderline = passing_input();
    borderline.dsr = 0.88;
    let rep = evaluate_strict_gate_v2(&StrictGateConfig::institutional_v2(), &borderline);
    assert_eq!(rep.verdict, GateVerdict::Watch);
    assert_eq!(rep.reasons, vec![RejectionReason::DsrBelowMin]);
}

#[test]
fn ev18_try_apis_fail_closed_with_typed_eval_error() {
    let y = vec![0.01, 0.02, -0.01, 0.03, 0.0, 0.01];
    let f_collinear = vec![vec![1.0, 2.0]; y.len()];
    assert_eq!(
        try_fit_ols_hac(&[0.01; 3], &vec![vec![1.0]; 3], 1, 252.0).unwrap_err(),
        EvalError::InsufficientData
    );
    assert_eq!(
        try_fit_ols_hac(&y, &vec![vec![1.0]; 5], 1, 252.0).unwrap_err(),
        EvalError::DimensionMismatch
    );
    assert_eq!(
        try_fit_ols_hac(&y, &f_collinear, 1, 0.0).unwrap_err(),
        EvalError::InvalidConfig
    );
    let mut y_nan = y.clone();
    y_nan[0] = f64::NAN;
    assert_eq!(
        try_fit_ols_hac(&y_nan, &f_collinear, 1, 252.0).unwrap_err(),
        EvalError::NonFiniteInput
    );
    assert_eq!(
        try_fit_ols_hac(&y, &f_collinear, 1, 252.0).unwrap_err(),
        EvalError::SingularMatrix
    );

    let non_sq = vec![vec![0.04, 0.01]];
    let cov_nan = vec![vec![f64::NAN, 0.0], vec![0.0, 0.04]];
    let cov_ok = vec![vec![0.04, 0.0], vec![0.0, 0.01]];
    assert_eq!(
        try_erc_weights(&non_sq, 100, 1e-6),
        Err(EvalError::DimensionMismatch)
    );
    assert_eq!(
        try_erc_weights(&cov_nan, 100, 1e-6),
        Err(EvalError::NonFiniteInput)
    );
    assert_eq!(
        try_erc_weights(&cov_ok, 0, 1e-6),
        Err(EvalError::InvalidConfig)
    );
    assert_eq!(try_hrp_weights(&non_sq), Err(EvalError::DimensionMismatch));
    assert_eq!(try_hrp_weights(&cov_nan), Err(EvalError::NonFiniteInput));
    assert_eq!(
        try_non_negative_qp(&cov_ok, &[0.1], 0.5, 100),
        Err(EvalError::DimensionMismatch)
    );
    assert_eq!(
        try_non_negative_qp(&cov_ok, &[f64::INFINITY, 0.1], 0.5, 100),
        Err(EvalError::NonFiniteInput)
    );
    assert_eq!(
        try_non_negative_qp(&cov_ok, &[0.1, 0.2], 0.5, 0),
        Err(EvalError::InvalidConfig)
    );
}
