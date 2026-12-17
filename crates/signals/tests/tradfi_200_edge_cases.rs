//! Edge-case behavioral tests: NaN/Inf fail-closed, zero-volume/count==0 bars,
//! SpecialDividend masking, weekend/extended/pre-reopen/DST transitions,
//! 4h vs 8h funding cadence normalization, 0.00% funding plateaus, and all RuleFilters.

#![forbid(unsafe_code)]

use std::num::NonZeroUsize;

use parangsae_core::{
    AbstainReason, AvailableTs, BarInterval, DecisionTime, EventTs, FundingCadence, Notional,
    Observation, Price, Qty, Ratio, ReceivedTs, ResampledBar, RuleAction, Timestamps,
    TradFiSchedule, TradFiSession, UtcMicros, VetoReason, VoteValue,
};
use parangsae_signals::{
    drive_tradfi_funding_z, evaluate_all_200, evaluate_slab, funding_observation, AssetCluster,
    CausalFrame, CausalWindow, FeatureScratch, FeatureSlab, InstrumentMeta, TradFiFundingZ,
};

const HOUR_US: i64 = 3_600_000_000;
const DAY_US: i64 = 24 * HOUR_US;

fn us(v: i64) -> UtcMicros {
    UtcMicros::from_micros(v)
}

fn obs<T>(event: i64, avail: i64, value: T) -> Observation<T> {
    Observation::new(
        Timestamps {
            event_ts: EventTs::from_micros(us(event)),
            available_ts: AvailableTs::from_micros(us(avail)),
            received_ts: ReceivedTs::from_micros(us(avail)),
        },
        value,
    )
}

fn bar_obs_flow(
    open_us: i64,
    interval: BarInterval,
    px: i64,
    vol_ticks: i64,
    count: u64,
) -> Observation<ResampledBar> {
    let p = Price::from_ticks(px).expect("p");
    let h = Price::from_ticks(px + 10_000_000).expect("h");
    let l = Price::from_ticks((px - 10_000_000).max(1)).expect("l");
    let qv = if vol_ticks > 0 {
        Some(Notional::from_ticks(2_000_000_i64 * 100_000_000).expect("qv"))
    } else {
        None
    };
    let bar = ResampledBar::new_with_flow(
        us(open_us),
        interval,
        p,
        h,
        l,
        p,
        Qty::from_ticks(vol_ticks).expect("qty"),
        count,
        qv,
        None,
    )
    .expect("bar");
    obs(open_us, open_us + interval.micros(), bar)
}

#[test]
fn non_finite_features_never_panic_and_map_to_invalid_feature_or_veto() {
    let decision = DecisionTime::from_micros(us(1_784_073_600 * 1_000_000 + 16 * HOUR_US));
    let mut slab = FeatureSlab::empty(
        decision,
        us(decision.micros().micros() - 1_000),
        BarInterval::D1,
        TradFiSession::RthLiquid,
        InstrumentMeta::us_equity_perp().with_spot_pair(true),
    );
    slab.bar_count = 100;
    slab.is_zero_volume = false;
    slab.has_funding_feed = true;
    slab.has_basis_feed = true;
    slab.has_order_flow_feed = true;
    slab.cluster_breadth = 10;

    // Inject NaN and +/-Inf across numeric fields.
    slab.close = f64::NAN;
    slab.open = f64::INFINITY;
    slab.high = f64::NAN;
    slab.low = f64::NEG_INFINITY;
    slab.ret_d1 = [Some(f64::NAN); 7];
    slab.ret_h1 = [Some(f64::INFINITY); 4];
    slab.gk_d1 = [Some(f64::NAN); 4];
    slab.parkinson_d1 = [Some(f64::NAN); 4];
    slab.gk_h1_20 = Some(f64::NAN);
    slab.rth_gk_short_ann = Some(f64::INFINITY);
    slab.vov_z_d1 = [Some(f64::NAN); 2];
    slab.overnight_gap_ret = Some(f64::NAN);
    slab.basis_bps_1h = Some(f64::INFINITY);
    slab.basis_z = [Some(f64::NAN); 3];
    slab.mark_last_div_bps = Some(f64::NEG_INFINITY);
    slab.cluster_dispersion_ratio = Some(f64::NAN);
    slab.quote_vol_24h = Some(f64::NAN);
    slab.fund_ann = [Some(f64::NAN); 5];
    slab.fund_active_z = [Some(f64::INFINITY); 3];
    slab.er_d1 = [Some(f64::NAN); 3];
    slab.er_h1 = [Some(f64::NAN); 3];
    slab.tbr_z = [Some(f64::NAN); 5];

    let eval = evaluate_slab(&slab);

    // Every NaN-fed alpha generator must Abstain (never silently Vote(0)).
    for id in [0usize, 3, 5, 30, 38, 80, 88, 96, 132, 168] {
        assert_eq!(
            eval.alpha_votes[id].value(),
            VoteValue::Abstain(AbstainReason::InvalidFeature),
            "alpha ID {id} must abstain InvalidFeature on NaN/Inf, got {:?}",
            eval.alpha_votes[id].value()
        );
    }

    // Rule guards reading NaN/Inf must fail closed to Veto (never silently Pass).
    assert_eq!(
        eval.rule_outputs[187 - 184].action(),
        RuleAction::Veto(VetoReason::GapShock)
    );
    assert_eq!(
        eval.rule_outputs[189 - 184].action(),
        RuleAction::Veto(VetoReason::ExtremeVolatility)
    );
    assert_eq!(
        eval.rule_outputs[190 - 184].action(),
        RuleAction::Veto(VetoReason::VolOfVolStress)
    );
    assert_eq!(
        eval.rule_outputs[191 - 184].action(),
        RuleAction::Veto(VetoReason::DispersionShock)
    );
    assert_eq!(
        eval.rule_outputs[194 - 184].action(),
        RuleAction::Veto(VetoReason::ThinLiquidity)
    );
    assert_eq!(
        eval.rule_outputs[195 - 184].action(),
        RuleAction::Veto(VetoReason::BasisDislocation)
    );
    assert_eq!(
        eval.rule_outputs[196 - 184].action(),
        RuleAction::Veto(VetoReason::MarkLastDivergence)
    );
}

#[test]
fn zero_volume_and_count_zero_bars_trigger_illiquid_veto_and_volume_abstains() {
    // 2026-07-15 15:00 EDT = 19:00 UTC (RthLiquid)
    let decision_us = 1_784_073_600 * 1_000_000 + 19 * HOUR_US;
    let decision = DecisionTime::from_micros(us(decision_us));
    let bar = bar_obs_flow(
        decision_us - HOUR_US,
        BarInterval::H1,
        100_000_000_000,
        0,
        0,
    );
    let w_h1 = CausalWindow::from_views(
        decision,
        NonZeroUsize::new(8).unwrap(),
        bar.causal_at(decision),
    )
    .unwrap();

    let frame = CausalFrame::builder(decision, BarInterval::H1, InstrumentMeta::us_equity_yahoo())
        .bars_h1(&w_h1)
        .build()
        .unwrap();
    let mut scratch = FeatureScratch::new();
    let (bundle, _) = evaluate_all_200(&frame, &mut scratch).unwrap();

    // ID 193 = rule_zero_volume_bar_veto
    assert_eq!(
        bundle.rule_outputs()[193 - 184].action(),
        RuleAction::Veto(VetoReason::IlliquidBar)
    );
    // Family 3 (80..=106) -> NoFundingFeed on Yahoo
    for id in 80..=106 {
        assert_eq!(
            bundle.alpha_votes()[id].abstain_reason(),
            Some(AbstainReason::NoFundingFeed),
            "Yahoo feed must abstain NoFundingFeed on ID {id}"
        );
    }
    // Family 5A (132..=139) -> NoOrderFlowFeed when taker flow absent
    for id in 132..=139 {
        assert_eq!(
            bundle.alpha_votes()[id].abstain_reason(),
            Some(AbstainReason::NoOrderFlowFeed)
        );
    }
    // Family 5B (140..=149) -> ZeroVolumeBar
    for id in 140..=149 {
        assert_eq!(
            bundle.alpha_votes()[id].abstain_reason(),
            Some(AbstainReason::ZeroVolumeBar)
        );
    }
}

#[test]
fn special_dividend_1h_funding_masks_family3_vetoes_rule192_and_masks_tradfi_funding_z() {
    let decision_us = 1_784_073_600 * 1_000_000 + 19 * HOUR_US;
    let decision = DecisionTime::from_micros(us(decision_us));
    let bar = bar_obs_flow(
        decision_us - HOUR_US,
        BarInterval::H1,
        100_000_000_000,
        100_000_000_000,
        50,
    );

    // 20 regular 8h rows followed by a 1h SpecialDividend row 2 hours before decision.
    let slot_8h = 8 * HOUR_US;
    let base_f = ((decision_us - 24 * slot_8h) / slot_8h) * slot_8h;
    let mut fund_rows = Vec::new();
    for i in 0..20_i64 {
        let ft = base_f + i * slot_8h;
        fund_rows.push(
            funding_observation(
                us(ft),
                Ratio::from_ticks((i + 1) * 10_000),
                8,
                ReceivedTs::from_micros(us(ft)),
            )
            .unwrap(),
        );
    }
    let spec_div_ft = decision_us - 2 * HOUR_US;
    fund_rows.push(
        funding_observation(
            us(spec_div_ft),
            Ratio::from_ticks(500_000),
            1,
            ReceivedTs::from_micros(us(spec_div_ft)),
        )
        .unwrap(),
    );

    let cap = NonZeroUsize::new(64).unwrap();
    let w_h1 = CausalWindow::from_views(decision, cap, bar.causal_at(decision)).unwrap();
    let w_fund = CausalWindow::from_views(
        decision,
        cap,
        fund_rows.iter().filter_map(|r| r.causal_at(decision)),
    )
    .unwrap();

    let frame = CausalFrame::builder(decision, BarInterval::H1, InstrumentMeta::us_equity_perp())
        .bars_h1(&w_h1)
        .funding(&w_fund)
        .build()
        .unwrap();
    let mut scratch = FeatureScratch::new();
    let (bundle, _) = evaluate_all_200(&frame, &mut scratch).unwrap();

    assert_eq!(
        bundle.funding_cadence(),
        FundingCadence::Hours1SpecialDividend
    );
    assert_eq!(
        bundle.rule_outputs()[192 - 184].action(),
        RuleAction::Veto(VetoReason::SpecialDividendWindow)
    );
    for id in 80..=95 {
        assert_eq!(
            bundle.alpha_votes()[id].abstain_reason(),
            Some(AbstainReason::SpecialDividendMasked),
            "ID {id} must be SpecialDividendMasked"
        );
    }

    // Cadence-aware standalone TradFiFundingZ also masks SpecialDividend cleanly (returns Ok(None)).
    let tf_fz =
        TradFiFundingZ::<15>::new(BarInterval::H1, FundingCadence::Hours8, 10, 2.0).unwrap();
    let out = drive_tradfi_funding_z(&tf_fz, &[bar], &fund_rows, decision).unwrap();
    assert_eq!(out, None);
}

#[test]
fn funding_4h_vs_8h_cadence_normalizes_identically_and_excludes_zero_plateaus() {
    let decision_us = 1_784_073_600 * 1_000_000 + 19 * HOUR_US;
    let decision = DecisionTime::from_micros(us(decision_us));
    let bar = bar_obs_flow(
        decision_us - HOUR_US,
        BarInterval::H1,
        100_000_000_000,
        100_000_000_000,
        50,
    );

    // Construct 8h equity funding (3 periods/day) with 20 active rows + 20 interleaved 0.00% plateaus.
    // Construct 4h metals funding (6 periods/day) with EXACTLY HALF the per-slot rate -> identical annualized rate!
    let mut f_8h = Vec::new();
    let mut f_4h = Vec::new();
    let slot_8h = 8 * HOUR_US;
    let slot_4h = 4 * HOUR_US;
    let end_8h = ((decision_us - 120_000_000) / slot_8h) * slot_8h;
    let end_4h = ((decision_us - 120_000_000) / slot_4h) * slot_4h;

    for i in 0..40_i64 {
        let rate_8h = if i % 2 == 0 {
            0 // 0.00% plateau!
        } else {
            // negative recent active rates to test strict_neg_streak too
            let k = i / 2;
            if k >= 15 {
                -40_000 - (k - 15) * 2_000
            } else {
                20_000 + k * 2_000
            }
        };
        let ft8 = end_8h - (39 - i) * slot_8h;
        f_8h.push(
            funding_observation(
                us(ft8),
                Ratio::from_ticks(rate_8h),
                8,
                ReceivedTs::from_micros(us(ft8)),
            )
            .unwrap(),
        );
    }

    for i in 0..80_i64 {
        // Mirror the exact same annualized rate at 4h cadence (half per-slot rate)
        let bucket = i / 2;
        let rate_8h = if bucket % 2 == 0 {
            0
        } else {
            let k = bucket / 2;
            if k >= 15 {
                -40_000 - (k - 15) * 2_000
            } else {
                20_000 + k * 2_000
            }
        };
        let ft4 = end_4h - (79 - i) * slot_4h;
        f_4h.push(
            funding_observation(
                us(ft4),
                Ratio::from_ticks(rate_8h / 2),
                4,
                ReceivedTs::from_micros(us(ft4)),
            )
            .unwrap(),
        );
    }

    let cap = NonZeroUsize::new(128).unwrap();
    let w_h1 = CausalWindow::from_views(decision, cap, bar.causal_at(decision)).unwrap();
    let wf8 = CausalWindow::from_views(
        decision,
        cap,
        f_8h.iter().filter_map(|r| r.causal_at(decision)),
    )
    .unwrap();
    let wf4 = CausalWindow::from_views(
        decision,
        cap,
        f_4h.iter().filter_map(|r| r.causal_at(decision)),
    )
    .unwrap();

    let mut scratch = FeatureScratch::new();
    let frame8 = CausalFrame::builder(decision, BarInterval::H1, InstrumentMeta::us_equity_perp())
        .bars_h1(&w_h1)
        .funding(&wf8)
        .build()
        .unwrap();
    let frame4 = CausalFrame::builder(decision, BarInterval::H1, InstrumentMeta::metals_perp())
        .bars_h1(&w_h1)
        .funding(&wf4)
        .build()
        .unwrap();

    let (b8, _) = evaluate_all_200(&frame8, &mut scratch).unwrap();
    let (b4, _) = evaluate_all_200(&frame4, &mut scratch).unwrap();

    assert_eq!(b8.funding_cadence(), FundingCadence::Hours8);
    assert_eq!(b4.funding_cadence(), FundingCadence::Hours4);
    // 72h & 7d annualized carry votes must match closely across 4h vs 8h cadence!
    let v8_7d = b8.alpha_votes()[82].active_score_ticks().unwrap();
    let v4_7d = b4.alpha_votes()[82].active_score_ticks().unwrap();
    assert!(
        (v8_7d - v4_7d).abs() < 2_000_000,
        "4h and 8h equivalent annualized funding should match: 8h={v8_7d}, 4h={v4_7d}"
    );
    // ActiveFundingZ (88, 89) must be active despite 50% 0.00% plateaus, and strict_neg_streak (86) positive!
    assert!(b8.alpha_votes()[88].is_active());
    assert!(b8.alpha_votes()[86].active_score_ticks().unwrap() > 0);
}

#[test]
fn weekend_extended_pre_reopen_dst_and_session_aware_gaps_behave_accurately() {
    let mut scratch = FeatureScratch::new();

    // 1. Saturday 2026-07-18 15:00 UTC -> UnderlyingClosed (Rule 184 Veto)
    let sat_us = (1_784_073_600 + 3 * 86_400 + 15 * 3_600) * 1_000_000;
    let d_sat = DecisionTime::from_micros(us(sat_us));
    let bar_sat = bar_obs_flow(
        sat_us - HOUR_US,
        BarInterval::H1,
        100_000_000_000,
        10_000_000_000,
        10,
    );
    let w_sat = CausalWindow::from_views(
        d_sat,
        NonZeroUsize::new(8).unwrap(),
        bar_sat.causal_at(d_sat),
    )
    .unwrap();
    let f_sat = CausalFrame::builder(d_sat, BarInterval::H1, InstrumentMeta::us_equity_perp())
        .bars_h1(&w_sat)
        .build()
        .unwrap();
    let (b_sat, _) = evaluate_all_200(&f_sat, &mut scratch).unwrap();
    assert_eq!(b_sat.session(), TradFiSession::UnderlyingClosed);
    assert_eq!(
        b_sat.rule_outputs()[184 - 184].action(),
        RuleAction::Veto(VetoReason::UnderlyingClosed)
    );

    // 2. Pre-reopen auction: Wed 2026-07-15 09:20 EDT = 13:20 UTC -> Rule 186 Veto
    let auc_us = 1_784_073_600 * 1_000_000 + 13 * HOUR_US + 20 * 60_000_000;
    let d_auc = DecisionTime::from_micros(us(auc_us));
    let bar_auc = bar_obs_flow(
        auc_us - 900_000_000 - 5 * 60_000_000,
        BarInterval::M15,
        100_000_000_000,
        10_000_000_000,
        10,
    );
    let w_auc = CausalWindow::from_views(
        d_auc,
        NonZeroUsize::new(8).unwrap(),
        bar_auc.causal_at(d_auc),
    )
    .unwrap();
    let f_auc = CausalFrame::builder(d_auc, BarInterval::M15, InstrumentMeta::us_equity_perp())
        .bars_m15(&w_auc)
        .build()
        .unwrap();
    let (b_auc, _) = evaluate_all_200(&f_auc, &mut scratch).unwrap();
    assert_eq!(b_auc.session(), TradFiSession::PreReopenAuction);
    assert_eq!(
        b_auc.rule_outputs()[186 - 184].action(),
        RuleAction::Veto(VetoReason::PreReopenAuction)
    );

    // 3. DST shift check: 20:00 UTC on Fri 2026-10-30 (EDT -> 16:00 EDT = ExtendedHours, Rule 185 Dampen)
    //    vs 20:00 UTC on Mon 2026-11-02 (EST -> 15:00 EST = RthLiquid, Rule 185 Pass!)
    // 2026-10-30T00:00:00Z = 1_793_318_400 s; 2026-11-02T00:00:00Z = 1_793_577_600 s
    let edt_20z = 1_793_318_400 * 1_000_000 + 20 * HOUR_US;
    let est_20z = 1_793_577_600 * 1_000_000 + 20 * HOUR_US;
    let d_edt = DecisionTime::from_micros(us(edt_20z));
    let d_est = DecisionTime::from_micros(us(est_20z));
    let bar_edt = bar_obs_flow(
        edt_20z - HOUR_US,
        BarInterval::H1,
        100_000_000_000,
        10_000_000_000,
        10,
    );
    let bar_est = bar_obs_flow(
        est_20z - HOUR_US,
        BarInterval::H1,
        100_000_000_000,
        10_000_000_000,
        10,
    );
    let w_edt = CausalWindow::from_views(
        d_edt,
        NonZeroUsize::new(8).unwrap(),
        bar_edt.causal_at(d_edt),
    )
    .unwrap();
    let w_est = CausalWindow::from_views(
        d_est,
        NonZeroUsize::new(8).unwrap(),
        bar_est.causal_at(d_est),
    )
    .unwrap();
    let (b_edt, _) = evaluate_all_200(
        &CausalFrame::builder(d_edt, BarInterval::H1, InstrumentMeta::us_equity_perp())
            .bars_h1(&w_edt)
            .build()
            .unwrap(),
        &mut scratch,
    )
    .unwrap();
    let (b_est, _) = evaluate_all_200(
        &CausalFrame::builder(d_est, BarInterval::H1, InstrumentMeta::us_equity_perp())
            .bars_h1(&w_est)
            .build()
            .unwrap(),
        &mut scratch,
    )
    .unwrap();
    assert_eq!(b_edt.session(), TradFiSession::ExtendedHours);
    assert_eq!(
        b_edt.rule_outputs()[185 - 184].action(),
        RuleAction::Dampen {
            scale_bps: 5_000,
            reason: VetoReason::ExtendedHoursDampen
        }
    );
    assert_eq!(b_est.session(), TradFiSession::RthLiquid);
    assert_eq!(b_est.rule_outputs()[185 - 184].action(), RuleAction::Pass);

    // 4. Session-aware gap check: Yahoo Fri -> Mon D1 (+3d) is NOT a gap (Rule 197 Pass),
    //    whereas a missing RTH weekday H1 bar IS a gap (Rule 197 Veto(StaleFeed)).
    let fri_d1 = 1_793_318_400 * 1_000_000; // 2026-10-30
    let mon_d1 = fri_d1 + 3 * DAY_US; // 2026-11-02
    let d_mon = DecisionTime::from_micros(us(mon_d1 + DAY_US));
    let d1_bars = [
        bar_obs_flow(fri_d1, BarInterval::D1, 100_000_000_000, 10_000_000_000, 10),
        bar_obs_flow(mon_d1, BarInterval::D1, 101_000_000_000, 10_000_000_000, 10),
    ];
    let w_d1 = CausalWindow::from_views(
        d_mon,
        NonZeroUsize::new(8).unwrap(),
        d1_bars.iter().filter_map(|r| r.causal_at(d_mon)),
    )
    .unwrap();
    let (b_d1, _) = evaluate_all_200(
        &CausalFrame::builder(d_mon, BarInterval::D1, InstrumentMeta::us_equity_yahoo())
            .bars_d1(&w_d1)
            .build()
            .unwrap(),
        &mut scratch,
    )
    .unwrap();
    assert_eq!(b_d1.rule_outputs()[197 - 184].action(), RuleAction::Pass);

    // Missing RTH H1 bar at 15:00 UTC (11:00 EDT) between 14:00 UTC and 16:00 UTC -> gap!
    let wed_base = 1_784_073_600 * 1_000_000;
    let h1_gap = [
        bar_obs_flow(
            wed_base + 14 * HOUR_US,
            BarInterval::H1,
            100_000_000_000,
            10_000_000_000,
            10,
        ),
        bar_obs_flow(
            wed_base + 16 * HOUR_US,
            BarInterval::H1,
            101_000_000_000,
            10_000_000_000,
            10,
        ),
    ];
    let d_gap = DecisionTime::from_micros(us(wed_base + 17 * HOUR_US));
    let w_gap = CausalWindow::from_views(
        d_gap,
        NonZeroUsize::new(8).unwrap(),
        h1_gap.iter().filter_map(|r| r.causal_at(d_gap)),
    )
    .unwrap();
    let (b_gap, _) = evaluate_all_200(
        &CausalFrame::builder(d_gap, BarInterval::H1, InstrumentMeta::us_equity_perp())
            .bars_h1(&w_gap)
            .build()
            .unwrap(),
        &mut scratch,
    )
    .unwrap();
    assert_eq!(
        b_gap.rule_outputs()[197 - 184].action(),
        RuleAction::Veto(VetoReason::StaleFeed)
    );
}

#[test]
fn rule_crypto_proxy_cap_and_leveraged_etf_exclusion_enforce_exact_bounds() {
    let decision = DecisionTime::from_micros(us(1_784_073_600 * 1_000_000 + 18 * HOUR_US));
    let mut cp_slab = FeatureSlab::empty(
        decision,
        us(decision.micros().micros() - 1_000),
        BarInterval::D1,
        TradFiSession::RthLiquid,
        InstrumentMeta::crypto_proxy_perp(),
    );
    cp_slab.bar_count = 100;
    cp_slab.is_zero_volume = false;
    cp_slab.crypto_proxy_active_share_bps = 5_000; // 50% share -> cap to 25% => 5_000 bps dampen
    let cp_eval = evaluate_slab(&cp_slab);
    assert_eq!(
        cp_eval.rule_outputs[198 - 184].action(),
        RuleAction::Dampen {
            scale_bps: 5_000,
            reason: VetoReason::CryptoProxyCap
        }
    );
    assert_eq!(cp_eval.rule_outputs[199 - 184].action(), RuleAction::Pass);

    let etf_slab = FeatureSlab::empty(
        decision,
        us(decision.micros().micros() - 1_000),
        BarInterval::D1,
        TradFiSession::RthLiquid,
        InstrumentMeta::new(
            AssetCluster::LeveragedEtf,
            TradFiSchedule::UsEquityEtf,
            FundingCadence::Hours8,
            true,
            false,
        ),
    );
    let etf_eval = evaluate_slab(&etf_slab);
    assert_eq!(
        etf_eval.rule_outputs[199 - 184].action(),
        RuleAction::Veto(VetoReason::ExcludedInstrument)
    );
}

#[test]
fn tradfi_funding_z_masks_jittered_special_dividend_and_preserves_regular_jitter() {
    let decision_us = 1_784_073_600 * 1_000_000 + 19 * HOUR_US;
    let decision = DecisionTime::from_micros(us(decision_us));
    let bars = [bar_obs_flow(
        decision_us - HOUR_US,
        BarInterval::H1,
        100_000_000_000,
        100_000_000_000,
        50,
    )];

    let slot_8h = 8 * HOUR_US;
    let end_8h = ((decision_us - 120_000_000) / slot_8h) * slot_8h;
    let mut base_rows = Vec::new();
    for i in 0..16_i64 {
        let ft = end_8h - (15 - i) * slot_8h;
        // Include realistic +2ms jitter on the newest regular 8h negative settlement.
        let jittered_ft = if i == 15 { ft + 2_000 } else { ft };
        let rate = if i == 15 { -50_000 } else { 10_000 + i * 2_000 };
        base_rows.push(
            funding_observation(
                us(jittered_ft),
                Ratio::from_ticks(rate),
                8,
                ReceivedTs::from_micros(us(jittered_ft)),
            )
            .unwrap(),
        );
    }

    let tf_fz =
        TradFiFundingZ::<15>::new(BarInterval::H1, FundingCadence::Hours8, 10, 2.0).unwrap();

    // 1. Regular 8h negative settlement with +2ms jitter must NOT be misclassified as SpecialDividend.
    let regular_out = drive_tradfi_funding_z(&tf_fz, &bars, &base_rows, decision)
        .expect("regular jitter must evaluate cleanly");
    assert!(
        regular_out.is_some(),
        "regular 8h settlement with +2ms jitter should emit a computed signal"
    );

    // 2. Jittered SpecialDividend rows (+999ms, +1001ms, +2500ms) with negative rate mask output even if interval_hours=8.
    let hour_boundary = ((decision_us - 2 * HOUR_US) / HOUR_US) * HOUR_US;
    for &(offset_us, iv_h) in &[
        (500_000_i64, 8_u8),
        (999_000, 8),
        (1_001_000, 8),
        (2_500_000, 8),
        (1_002_000, 1),
    ] {
        let mut rows = base_rows.clone();
        let sd_ft = hour_boundary + offset_us;
        rows.push(
            funding_observation(
                us(sd_ft),
                Ratio::from_ticks(-400_000),
                iv_h,
                ReceivedTs::from_micros(us(sd_ft)),
            )
            .unwrap(),
        );
        rows.sort_by_key(|o| o.timestamps().available_ts.micros().micros());
        let masked_out = drive_tradfi_funding_z(&tf_fz, &bars, &rows, decision).unwrap();
        assert_eq!(
            masked_out, None,
            "SpecialDividend at offset={offset_us}us iv={iv_h} must mask TradFiFundingZ"
        );
    }

    // 3. A +1001ms row with positive rate and interval_hours=8 is outside the negative-rate dividend rule.
    let mut pos_rows = base_rows;
    let pos_ft = hour_boundary + 1_001_000;
    pos_rows.push(
        funding_observation(
            us(pos_ft),
            Ratio::from_ticks(150_000),
            8,
            ReceivedTs::from_micros(us(pos_ft)),
        )
        .unwrap(),
    );
    pos_rows.sort_by_key(|o| o.timestamps().available_ts.micros().micros());
    let pos_out = drive_tradfi_funding_z(&tf_fz, &bars, &pos_rows, decision).unwrap();
    assert!(
        pos_out.is_some(),
        "positive rate with interval_hours=8 must not be treated as SpecialDividend"
    );
}
