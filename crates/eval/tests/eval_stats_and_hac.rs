use parangsae_eval::{
    annualized_sharpe, bh_fdr, boot_mdd_quantiles, cpcv_splits, cscv_pbo,
    daily_vs_monthly_sr_ratio, dsr, fit_ols_hac, hhi, max_drawdown, norm_cdf, norm_inv_cdf,
    p7d_idio_perm, p7d_signal_perm, psr, sample_skew_kurtosis, sortino_ratio, tail_corr_worst_pct,
    SplitMix64,
};

#[test]
fn ev01_norm_cdf_and_inv_cdf_round_trip() {
    assert!((norm_cdf(0.0) - 0.5).abs() < 1e-6);
    assert!((norm_cdf(1.959964) - 0.975).abs() < 1e-5);
    for p in [0.01, 0.05, 0.25, 0.5, 0.75, 0.95, 0.99] {
        let z = norm_inv_cdf(p);
        assert!((norm_cdf(z) - p).abs() < 1e-6);
    }
}

#[test]
fn ev02_psr_penalizes_negative_skew_at_equal_sharpe() {
    let p_neg = psr(0.10, 0.0, 252, -2.0, 6.0);
    let p_pos = psr(0.10, 0.0, 252, 2.0, 6.0);
    assert!(p_pos > p_neg);
    assert!(p_pos > 0.85);
}

#[test]
fn ev03_dsr_decreases_with_more_trials() {
    let d10 = dsr(0.12, 0.002, 500, 10, 0.0, 3.0);
    let d500 = dsr(0.12, 0.002, 500, 500, 0.0, 3.0);
    assert!(d10 > d500);
}

#[test]
fn ev04_bh_fdr_step_up_monotonicity() {
    let p = vec![0.001, 0.02, 0.04, 0.50];
    let q = bh_fdr(&p);
    assert_eq!(q.len(), 4);
    assert!((q[0] - 0.004).abs() < 1e-12);
    assert!(q[1] <= q[2]);
    assert!(q[2] <= q[3]);
    assert!((q[3] - 0.50).abs() < 1e-12);
}

#[test]
fn ev05_cscv_pbo_distinguishes_noise_from_true_alpha() {
    let mut rng = SplitMix64::new(42);
    let mut noise = Vec::new();
    for _ in 0..8 {
        let row: Vec<f64> = (0..240).map(|_| (rng.next_f64() - 0.5) * 0.02).collect();
        noise.push(row);
    }
    let pbo_noise = cscv_pbo(&noise, 6);
    assert!(pbo_noise >= 0.20, "noise pbo too low: {pbo_noise}");

    let mut mixed = noise;
    let winner: Vec<f64> = (0..240)
        .map(|i| 0.003 + if i % 2 == 0 { 0.002 } else { -0.002 })
        .collect();
    mixed.push(winner);
    let pbo_alpha = cscv_pbo(&mixed, 6);
    assert!(
        pbo_alpha < 0.05,
        "dominant alpha should have low pbo: {pbo_alpha}"
    );
}

#[test]
fn ev06_cpcv_splits_enforce_purge_and_embargo_zero_leakage() {
    let splits = cpcv_splits(100, 5, 2, 3, 2);
    assert_eq!(splits.len(), 10); // C(5,2) = 10
    for s in &splits {
        for &tr in &s.train_indices {
            for &te in &s.test_indices {
                assert_ne!(tr, te);
                if tr < te {
                    assert!(te - tr > 3, "purge gap violated: tr={tr} te={te}");
                } else {
                    assert!(tr - te > 2, "embargo gap violated: tr={tr} te={te}");
                }
            }
        }
    }
}

#[test]
fn ev07_five_factor_ols_hac_recovers_betas_alpha_and_idio_var() {
    let mut rng = SplitMix64::new(123);
    let n = 600usize;
    let mut factors = Vec::with_capacity(n);
    let mut y = Vec::with_capacity(n);
    let true_betas = [1.0, 0.3, -0.2, 0.4, 0.1];
    let true_alpha = 0.0005;
    let mut prev_e = 0.0;
    for _ in 0..n {
        let f: Vec<f64> = (0..5).map(|_| (rng.next_f64() - 0.5) * 0.02).collect();
        // Strongly autocorrelated residuals (AR(1) rho=0.7) so HAC SE > naive OLS SE.
        let shock = (rng.next_f64() - 0.5) * 0.004;
        let e = 0.7 * prev_e + shock;
        prev_e = e;
        let mut yt = true_alpha + e;
        for (b, fv) in true_betas.iter().zip(&f) {
            yt += b * fv;
        }
        factors.push(f);
        y.push(yt);
    }
    let res = fit_ols_hac(&y, &factors, 10, 252.0).expect("ols hac");
    for (got, want) in res.betas.iter().zip(&true_betas) {
        assert!(
            (got - want).abs() < 0.05,
            "beta mismatch: got={got} want={want}"
        );
    }
    assert!(
        res.hac_alpha_se > res.naive_alpha_se * 1.5,
        "HAC SE ({}) must exceed naive SE ({}) under AR(1) residuals",
        res.hac_alpha_se,
        res.naive_alpha_se
    );
    assert!(res.idio_var_share > 0.0 && res.idio_var_share < 1.0);
    assert!((res.r_squared + res.idio_var_share - 1.0).abs() < 1e-12);
}

#[test]
fn ev08_p7d_signal_perm_and_idio_reject_pure_beta_accept_alpha() {
    let mut rng = SplitMix64::new(999);
    let n = 400usize;
    let mut mkt = Vec::with_capacity(n);
    let mut sig = Vec::with_capacity(n);
    let mut alpha_ret = Vec::with_capacity(n);
    let mut factors = Vec::with_capacity(n);
    for _ in 0..n {
        let m = 0.0004 + (rng.next_f64() - 0.5) * 0.02;
        let s = if rng.next_f64() > 0.5 { 1.0 } else { -1.0 };
        mkt.push(m);
        sig.push(s);
        alpha_ret.push(0.002 * s + 0.0001 * (rng.next_f64() - 0.5));
        factors.push(vec![m]);
    }
    let p_sig_alpha = p7d_signal_perm(&sig, &alpha_ret, 200, 7, 7);
    assert!(p_sig_alpha < 0.05, "true alpha should pass: {p_sig_alpha}");

    let p_idio_beta = p7d_idio_perm(&mkt, &factors, 200, 7);
    assert!(
        p_idio_beta > 0.20,
        "pure beta must fail idio perm: {p_idio_beta}"
    );

    let pure_alpha: Vec<f64> = (0..n)
        .map(|_| 0.001 + (rng.next_f64() - 0.5) * 0.004)
        .collect();
    let p_idio_alpha = p7d_idio_perm(&pure_alpha, &factors, 200, 7);
    assert!(
        p_idio_alpha < 0.05,
        "true alpha must pass idio perm: {p_idio_alpha}"
    );
}

#[test]
fn ev09_stationary_block_bootstrap_quantiles_ordered() {
    let mut rng = SplitMix64::new(321);
    let rets: Vec<f64> = (0..252)
        .map(|_| 0.0003 + (rng.next_f64() - 0.5) * 0.025)
        .collect();
    let q = boot_mdd_quantiles(&rets, 200, 10.0, 77);
    assert!(q.boot_mdd_95 >= q.boot_mdd_90);
    assert!(q.boot_mdd_90 > 0.0 && q.boot_mdd_95 < 1.0);
    assert!(q.tuw_95_days > 0);
}

#[test]
fn ev10_hhi_tail_corr_sortino_and_sr_ratio() {
    assert!((hhi(&[0.25, 0.25, 0.25, 0.25]) - 0.25).abs() < 1e-12);
    assert!((hhi(&[1.0, 0.0, 0.0]) - 1.0).abs() < 1e-12);

    let bench: Vec<f64> = (0..100).map(|i| -0.05 + (i as f64) * 0.001).collect();
    let tc = tail_corr_worst_pct(&bench, &bench, 0.05);
    assert!((tc - 1.0).abs() < 1e-9);

    let mut rng = SplitMix64::new(55);
    let rets: Vec<f64> = (0..252)
        .map(|_| 0.0005 + (rng.next_f64() - 0.5) * 0.01)
        .collect();
    let sr = annualized_sharpe(&rets, 0.0, 252.0);
    let so = sortino_ratio(&rets, 0.0, 252.0);
    assert!(sr.is_finite() && so.is_finite());
    assert!(max_drawdown(&rets) > 0.0);
    let (_sk, ku) = sample_skew_kurtosis(&rets);
    assert!(ku > 1.0);
    let ratio = daily_vs_monthly_sr_ratio(&rets, 21);
    assert!(ratio.is_finite() && ratio > 0.0);
}
