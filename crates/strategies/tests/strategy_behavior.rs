//! Comprehensive behavioral unit and property tests for `parangsae-strategies`
//! and its integration with `parangsae-regime`.
//!
//! Zero floating-point tokens anywhere in this file.

#![forbid(unsafe_code)]

use parangsae_core::{
    AlphaVote, BarInterval, DecisionTime, FundingCadence, MarketRegime, RegimeMetrics,
    RegimePermission, RegimeVerdict, RuleOutput, SignalBundle, SignalFamily, SignalId, Symbol,
    TradFiSession, UtcMicros, VetoReason, ALPHA_SIGNAL_COUNT, BPS_SCALE, RULE_SIGNAL_COUNT,
    SIGNAL_SCORE_SCALE,
};
use parangsae_regime::{classify_bundle, RegimeConfig};
use parangsae_strategies::{
    aggregate, aggregate_for_symbol, aggregate_with_version, allocate_portfolio, AggregationConfig,
    AssetCluster, CapGroup, DecisionFlatReason, PortfolioCapConfig, StrategyError,
    SymbolDecisionInput, TransitionKind, ALPHA_FAMILY_COUNT, ENGINE_VERSION,
};
use proptest::prelude::*;

fn d_ts() -> DecisionTime {
    DecisionTime::from_micros(UtcMicros::from_micros(1_780_000_000_000_000))
}

fn close_ts() -> UtcMicros {
    UtcMicros::from_micros(1_779_999_999_000_000)
}

fn sym(name: &str) -> Symbol {
    Symbol::new(name).expect("valid symbol")
}

fn trending_verdict() -> RegimeVerdict {
    RegimeVerdict::with_defaults(d_ts(), MarketRegime::TrendingLowVol, 9_500)
        .expect("trending verdict")
}

fn deterministic_shuffle<T>(items: &mut [T], seed: u64) {
    let mut state = seed | 1;
    for i in (1..items.len()).rev() {
        state = state
            .wrapping_mul(6_364_136_223_846_793_005)
            .wrapping_add(1_442_695_040_888_963_407);
        let j = (state as usize) % (i + 1);
        items.swap(i, j);
    }
}

#[test]
fn worst_case_184_votes_at_extremes_never_overflow_and_stay_bounded() {
    let cfg = AggregationConfig::tradfi_primary();
    let verdict = trending_verdict();
    for score in [SIGNAL_SCORE_SCALE, -SIGNAL_SCORE_SCALE] {
        for all_same_cluster in [true, false] {
            let votes: Vec<AlphaVote> = (0..ALPHA_SIGNAL_COUNT)
                .map(|i| {
                    let fam = if all_same_cluster {
                        SignalFamily::ALPHA_FAMILIES[0]
                    } else {
                        SignalFamily::ALPHA_FAMILIES[i % ALPHA_FAMILY_COUNT]
                    };
                    let cluster = if all_same_cluster { 0 } else { (i % 4) as u8 };
                    AlphaVote::vote(SignalId::new(i as u16), fam, cluster, score).expect("vote")
                })
                .collect();
            let rules: Vec<RuleOutput> = (0..RULE_SIGNAL_COUNT)
                .map(|i| RuleOutput::pass(SignalId::new((ALPHA_SIGNAL_COUNT + i) as u16)))
                .collect();
            let bundle = SignalBundle::new(
                d_ts(),
                close_ts(),
                BarInterval::H1,
                TradFiSession::RthLiquid,
                FundingCadence::Hours8,
                RegimeMetrics::neutral(),
                votes,
                rules,
            )
            .expect("bundle");

            let dec =
                aggregate_for_symbol(&sym("NVDAUSDT"), &bundle, &verdict, &cfg, 0).expect("agg");
            assert!(dec.target_ticks().abs() <= SIGNAL_SCORE_SCALE);
            assert_eq!(dec.target_ticks(), dec.attribution().final_target_ticks);
            if all_same_cluster {
                assert_eq!(
                    dec.flat_reason(),
                    Some(DecisionFlatReason::InsufficientFamilies)
                );
                assert_eq!(dec.target_ticks(), 0);
            } else {
                assert_eq!(dec.target_ticks(), score);
                assert_eq!(dec.attribution().active_family_count, 7);
                assert_eq!(dec.attribution().active_weighted_families, 6);
                assert_eq!(dec.attribution().agreement_bps, BPS_SCALE);
                assert_eq!(dec.attribution().transition, TransitionKind::Enter);
            }
        }
    }
}

#[test]
fn conflict_floor_boundary_is_exact() {
    let cfg = AggregationConfig::tradfi_primary(); // conflict_floor_bps = 3_000
    let verdict = trending_verdict(); // F0=10_000, F2=10_000

    // Let u0 = +64_995_000, u2 = -35_005_000 -> net = 29_990_000, gross = 100_000_000
    // agreement_bps = 2_999 < 3_000 -> strictly Flat(SignalConflict { agreement_bps: 2_999 }).
    let below = SignalBundle::new(
        d_ts(),
        close_ts(),
        BarInterval::H1,
        TradFiSession::RthLiquid,
        FundingCadence::Hours8,
        RegimeMetrics::neutral(),
        vec![
            AlphaVote::vote(
                SignalId::new(0),
                SignalFamily::RthTrendMomentum,
                0,
                64_995_000,
            )
            .expect("v0"),
            AlphaVote::vote(
                SignalId::new(54),
                SignalFamily::CrossAssetRelative,
                0,
                -35_005_000,
            )
            .expect("v2"),
        ],
        vec![],
    )
    .expect("below");
    let dec_below = aggregate(&below, &verdict, &cfg, 0).expect("dec_below");
    assert_eq!(dec_below.target_ticks(), 0);
    assert_eq!(
        dec_below.flat_reason(),
        Some(DecisionFlatReason::SignalConflict {
            agreement_bps: 2_999
        })
    );

    // Let u0 = +65_000_000, u2 = -35_000_000 -> net = 30_000_000, gross = 100_000_000
    // agreement_bps = 3_000 == floor -> passes conflict gate (not SignalConflict).
    let at_floor = SignalBundle::new(
        d_ts(),
        close_ts(),
        BarInterval::H1,
        TradFiSession::RthLiquid,
        FundingCadence::Hours8,
        RegimeMetrics::neutral(),
        vec![
            AlphaVote::vote(
                SignalId::new(0),
                SignalFamily::RthTrendMomentum,
                0,
                65_000_000,
            )
            .expect("v0"),
            AlphaVote::vote(
                SignalId::new(54),
                SignalFamily::CrossAssetRelative,
                0,
                -35_000_000,
            )
            .expect("v2"),
        ],
        vec![],
    )
    .expect("at_floor");
    let dec_at = aggregate(&at_floor, &verdict, &cfg, 0).expect("dec_at");
    assert_eq!(dec_at.attribution().agreement_bps, 3_000);
    assert_ne!(
        dec_at.flat_reason(),
        Some(DecisionFlatReason::SignalConflict {
            agreement_bps: 3_000
        })
    );
}

#[test]
fn schmitt_deadband_hysteresis_and_reduce_only_transitions() {
    let cfg = AggregationConfig::tradfi_primary(); // entry=20M, exit=10M, delta=15M
    let verdict = trending_verdict();

    let make_bundle = |score: i64| {
        SignalBundle::new(
            d_ts(),
            close_ts(),
            BarInterval::H1,
            TradFiSession::RthLiquid,
            FundingCadence::Hours8,
            RegimeMetrics::neutral(),
            vec![
                AlphaVote::vote(SignalId::new(0), SignalFamily::RthTrendMomentum, 0, score)
                    .expect("v0"),
                AlphaVote::vote(
                    SignalId::new(54),
                    SignalFamily::CrossAssetRelative,
                    0,
                    score,
                )
                .expect("v2"),
            ],
            vec![],
        )
        .expect("bundle")
    };

    // 1. Sub-deadband (19_999_999 < 20_000_000) from flat -> HoldDeadband, accept=false.
    let d_hold = aggregate(&make_bundle(19_999_999), &verdict, &cfg, 0).expect("hold");
    assert_eq!(d_hold.target_ticks(), 0);
    assert!(!d_hold.accept());
    assert_eq!(
        d_hold.attribution().transition,
        TransitionKind::HoldDeadband
    );

    // 2. At entry deadband (20_000_000) from flat -> Enter, accept=true.
    let d_enter = aggregate(&make_bundle(20_000_000), &verdict, &cfg, 0).expect("enter");
    assert_eq!(d_enter.target_ticks(), 20_000_000);
    assert!(d_enter.accept());
    assert_eq!(d_enter.attribution().transition, TransitionKind::Enter);

    // 3. Within hysteresis band (cand=55M vs prev=50M, |diff|=5M < 15M) -> HoldHysteresis, accept=false.
    let d_hyst = aggregate(&make_bundle(55_000_000), &verdict, &cfg, 50_000_000).expect("hyst");
    assert_eq!(d_hyst.target_ticks(), 50_000_000);
    assert!(!d_hyst.accept());
    assert_eq!(
        d_hyst.attribution().transition,
        TransitionKind::HoldHysteresis
    );

    // 4. Resize when |cand - prev| >= 15M -> Resize, accept=true.
    let d_resize = aggregate(&make_bundle(65_000_000), &verdict, &cfg, 50_000_000).expect("resize");
    assert_eq!(d_resize.target_ticks(), 65_000_000);
    assert!(d_resize.accept());
    assert_eq!(d_resize.attribution().transition, TransitionKind::Resize);

    // 5. Below exit hysteresis (9_999_999 < 10_000_000) -> ExitHysteresis, target=0, accept=true.
    let d_exit = aggregate(&make_bundle(9_999_999), &verdict, &cfg, 50_000_000).expect("exit");
    assert_eq!(d_exit.target_ticks(), 0);
    assert!(d_exit.accept());
    assert_eq!(
        d_exit.attribution().transition,
        TransitionKind::ExitHysteresis
    );

    // 6. Opposite sign >= entry (-25M from +50M) -> Flip, accept=true.
    let d_flip = aggregate(&make_bundle(-25_000_000), &verdict, &cfg, 50_000_000).expect("flip");
    assert_eq!(d_flip.target_ticks(), -25_000_000);
    assert!(d_flip.accept());
    assert_eq!(d_flip.attribution().transition, TransitionKind::Flip);

    // 7. ReduceOnly caps stale oversized prev even if |cand - prev| < rebalance_delta.
    let reduce_verdict = RegimeVerdict::new(
        d_ts(),
        MarketRegime::StressCrisis,
        RegimePermission::ReduceOnly {
            max_exposure_bps: 3_500,
        },
        [10_000, 0, 10_000, 0, 0, 0, 0],
        3_500,
        9_000,
    )
    .expect("reduce");
    // Candidate = 35M, prev = 45M (|diff|=10M < 15M rebalance delta), but ReduceOnly caps at 35M!
    let d_red =
        aggregate(&make_bundle(100_000_000), &reduce_verdict, &cfg, 45_000_000).expect("reduce");
    assert_eq!(d_red.target_ticks(), 35_000_000);
    assert!(d_red.accept());
    assert_eq!(d_red.attribution().transition, TransitionKind::Resize);
}

#[test]
fn end_to_end_regime_to_strategy_to_portfolio_pipeline() {
    let regime_cfg = RegimeConfig::tradfi_v1();
    let agg_cfg = AggregationConfig::tradfi_primary();
    let cap_cfg = PortfolioCapConfig::tradfi_v1();

    let metrics = RegimeMetrics {
        gk_vol_short_bps: 1_500,
        gk_vol_long_bps: 1_500,
        efficiency_ratio_bps: 6_000,
        vov_z_scaled: 0,
        dispersion_ratio_bps: 10_000,
        basis_abs_bps: 5,
    };

    let mk_decision = |symbol: &str, session: TradFiSession, score: i64, funding_score: i64| {
        let bundle = SignalBundle::new(
            d_ts(),
            close_ts(),
            BarInterval::H1,
            session,
            FundingCadence::Hours8,
            metrics,
            vec![
                AlphaVote::vote(SignalId::new(0), SignalFamily::RthTrendMomentum, 0, score)
                    .expect("v0"),
                AlphaVote::vote(
                    SignalId::new(54),
                    SignalFamily::CrossAssetRelative,
                    0,
                    score,
                )
                .expect("v2"),
                AlphaVote::vote(
                    SignalId::new(80),
                    SignalFamily::FundingBasisCarry,
                    0,
                    funding_score,
                )
                .expect("v3"),
            ],
            vec![],
        )
        .expect("bundle");
        let verdict = classify_bundle(&bundle, &regime_cfg).expect("regime");
        aggregate_for_symbol(&sym(symbol), &bundle, &verdict, &agg_cfg, 0).expect("agg")
    };

    // CryptoProxy sleeve: COIN + MSTR both at max conviction -> must cap combined at 25% (25M).
    let d_coin = mk_decision(
        "COINUSDT",
        TradFiSession::RthLiquid,
        SIGNAL_SCORE_SCALE,
        SIGNAL_SCORE_SCALE,
    );
    let d_mstr = mk_decision(
        "MSTRUSDT",
        TradFiSession::RthLiquid,
        SIGNAL_SCORE_SCALE,
        SIGNAL_SCORE_SCALE,
    );
    assert_eq!(d_coin.target_ticks(), SIGNAL_SCORE_SCALE);
    assert_eq!(d_mstr.target_ticks(), SIGNAL_SCORE_SCALE);

    // UsEquityBeta: NVDA during SpecialDividendWindow with opposing funding artifact (-1.0)
    // -> FundingBasisCarry is zeroed out by regime, so NVDA still enters at 75M (then capped to 40M).
    let d_nvda = mk_decision(
        "NVDAUSDT",
        TradFiSession::SpecialDividendWindow,
        SIGNAL_SCORE_SCALE,
        -SIGNAL_SCORE_SCALE,
    );
    assert_eq!(d_nvda.target_ticks(), 75_000_000);
    assert_eq!(d_nvda.attribution().agreement_bps, BPS_SCALE);

    // UnderlyingClosed -> forced flat regardless of maxed-out alpha votes.
    let d_aapl = mk_decision(
        "AAPLUSDT",
        TradFiSession::UnderlyingClosed,
        SIGNAL_SCORE_SCALE,
        SIGNAL_SCORE_SCALE,
    );
    assert!(d_aapl.is_flat());
    assert_eq!(
        d_aapl.flat_reason(),
        Some(DecisionFlatReason::SessionClosed)
    );

    // Commodities: XAU + CL -> combined capped at 40% (40M).
    let d_xau = mk_decision(
        "XAUUSDT",
        TradFiSession::RthLiquid,
        SIGNAL_SCORE_SCALE,
        SIGNAL_SCORE_SCALE,
    );
    let d_cl = mk_decision(
        "CLUSDT",
        TradFiSession::RthLiquid,
        SIGNAL_SCORE_SCALE,
        SIGNAL_SCORE_SCALE,
    );
    assert_eq!(d_xau.target_ticks(), SIGNAL_SCORE_SCALE);
    assert_eq!(d_cl.target_ticks(), SIGNAL_SCORE_SCALE);

    let (s_coin, s_mstr, s_nvda, s_aapl, s_xau, s_cl) = (
        sym("COINUSDT"),
        sym("MSTRUSDT"),
        sym("NVDAUSDT"),
        sym("AAPLUSDT"),
        sym("XAUUSDT"),
        sym("CLUSDT"),
    );
    let inputs = [
        SymbolDecisionInput {
            symbol: &s_coin,
            cluster: AssetCluster::CryptoProxy,
            decision: &d_coin,
        },
        SymbolDecisionInput {
            symbol: &s_mstr,
            cluster: AssetCluster::CryptoProxy,
            decision: &d_mstr,
        },
        SymbolDecisionInput {
            symbol: &s_nvda,
            cluster: AssetCluster::UsEquityBeta,
            decision: &d_nvda,
        },
        SymbolDecisionInput {
            symbol: &s_aapl,
            cluster: AssetCluster::UsEquityBeta,
            decision: &d_aapl,
        },
        SymbolDecisionInput {
            symbol: &s_xau,
            cluster: AssetCluster::PreciousMetals,
            decision: &d_xau,
        },
        SymbolDecisionInput {
            symbol: &s_cl,
            cluster: AssetCluster::Energy,
            decision: &d_cl,
        },
    ];

    let alloc = allocate_portfolio(&inputs, &cap_cfg).expect("allocate");
    assert!(alloc.total_gross_ticks <= cap_cfg.max_gross_ticks());
    assert!(alloc.crypto_proxy.gross_ticks <= 25_000_000);
    assert!(alloc.us_equity_beta.gross_ticks <= 40_000_000);
    assert!(alloc.commodities.gross_ticks <= 40_000_000);
    assert!(alloc.crypto_proxy.was_capped);
    assert!(alloc.us_equity_beta.was_capped);
    assert!(alloc.commodities.was_capped);
}

#[test]
fn standdown_rule_zero_dampen_and_timestamp_mismatch_are_enforced() {
    let cfg = AggregationConfig::tradfi_primary();
    let votes = vec![
        AlphaVote::vote(
            SignalId::new(0),
            SignalFamily::RthTrendMomentum,
            0,
            SIGNAL_SCORE_SCALE,
        )
        .expect("v0"),
        AlphaVote::vote(
            SignalId::new(54),
            SignalFamily::CrossAssetRelative,
            0,
            SIGNAL_SCORE_SCALE,
        )
        .expect("v2"),
    ];

    // RegimePermission::StandDown under non-SessionClosed regime -> ForcedFlat(RegimeStandDown).
    let bundle = SignalBundle::new(
        d_ts(),
        close_ts(),
        BarInterval::H1,
        TradFiSession::RthLiquid,
        FundingCadence::Hours8,
        RegimeMetrics::neutral(),
        votes.clone(),
        vec![],
    )
    .expect("bundle");
    let standdown = RegimeVerdict::new(
        d_ts(),
        MarketRegime::StressCrisis,
        RegimePermission::StandDown,
        [0; 7],
        0,
        BPS_SCALE,
    )
    .expect("standdown");
    let d_sd = aggregate(&bundle, &standdown, &cfg, 40_000_000).expect("sd");
    assert!(d_sd.is_flat());
    assert!(d_sd.accept());
    assert_eq!(
        d_sd.flat_reason(),
        Some(DecisionFlatReason::RegimeStandDown)
    );

    // RuleAction::Dampen { scale_bps: 0 } -> ForcedFlat(RuleDampenedToZero).
    let zero_damp_bundle = SignalBundle::new(
        d_ts(),
        close_ts(),
        BarInterval::H1,
        TradFiSession::RthLiquid,
        FundingCadence::Hours8,
        RegimeMetrics::neutral(),
        votes,
        vec![
            RuleOutput::dampen(SignalId::new(194), 0, VetoReason::ThinLiquidity)
                .expect("zero dampen"),
        ],
    )
    .expect("zd");
    let d_zd = aggregate(&zero_damp_bundle, &trending_verdict(), &cfg, 0).expect("d_zd");
    assert!(d_zd.is_flat());
    assert_eq!(
        d_zd.flat_reason(),
        Some(DecisionFlatReason::RuleDampenedToZero)
    );

    // Mismatched bundle vs regime decision_ts -> Err(DecisionTimestampMismatch).
    let other = DecisionTime::from_micros(UtcMicros::from_micros(1_780_000_005_000_000));
    let other_verdict =
        RegimeVerdict::with_defaults(other, MarketRegime::TrendingLowVol, 9_000).expect("ov");
    assert_eq!(
        aggregate(&bundle, &other_verdict, &cfg, 0),
        Err(StrategyError::DecisionTimestampMismatch {
            bundle_ts: d_ts(),
            regime_ts: other,
        })
    );
}

#[test]
fn non_breaching_portfolio_remains_unscaled() {
    let cap_cfg = PortfolioCapConfig::tradfi_v1();
    let cfg = AggregationConfig::tradfi_primary();
    let verdict = trending_verdict();

    let make = |symbol: &str, score: i64| {
        let bundle = SignalBundle::new(
            d_ts(),
            close_ts(),
            BarInterval::H1,
            TradFiSession::RthLiquid,
            FundingCadence::Hours8,
            RegimeMetrics::neutral(),
            vec![
                AlphaVote::vote(SignalId::new(0), SignalFamily::RthTrendMomentum, 0, score)
                    .expect("v0"),
                AlphaVote::vote(
                    SignalId::new(54),
                    SignalFamily::CrossAssetRelative,
                    0,
                    score,
                )
                .expect("v2"),
            ],
            vec![],
        )
        .expect("bundle");
        aggregate_for_symbol(&sym(symbol), &bundle, &verdict, &cfg, 0).expect("agg")
    };

    let d_coin = make("COINUSDT", 20_000_000);
    let d_nvda = make("NVDAUSDT", 30_000_000);
    let d_xau = make("XAUUSDT", -35_000_000);
    let (s_coin, s_nvda, s_xau) = (sym("COINUSDT"), sym("NVDAUSDT"), sym("XAUUSDT"));

    let alloc = allocate_portfolio(
        &[
            SymbolDecisionInput {
                symbol: &s_coin,
                cluster: AssetCluster::CryptoProxy,
                decision: &d_coin,
            },
            SymbolDecisionInput {
                symbol: &s_nvda,
                cluster: AssetCluster::UsEquityBeta,
                decision: &d_nvda,
            },
            SymbolDecisionInput {
                symbol: &s_xau,
                cluster: AssetCluster::PreciousMetals,
                decision: &d_xau,
            },
        ],
        &cap_cfg,
    )
    .expect("alloc");

    assert!(!alloc.total_gross_was_capped);
    assert!(!alloc.crypto_proxy.was_capped);
    assert!(!alloc.us_equity_beta.was_capped);
    assert!(!alloc.commodities.was_capped);
    assert_eq!(alloc.total_gross_ticks, 85_000_000);
    assert_eq!(alloc.total_net_ticks, 15_000_000);
    for t in &alloc.targets {
        assert!(!t.scaled);
        assert_eq!(t.allocated_target_ticks, t.raw_target_ticks);
    }
}

#[test]
fn portfolio_allocator_rejects_duplicate_symbol_and_timestamp_mismatch() {
    let cfg = AggregationConfig::tradfi_primary();
    let cap_cfg = PortfolioCapConfig::tradfi_v1();
    let verdict = trending_verdict();
    let bundle = SignalBundle::new(
        d_ts(),
        close_ts(),
        BarInterval::H1,
        TradFiSession::RthLiquid,
        FundingCadence::Hours8,
        RegimeMetrics::neutral(),
        vec![],
        vec![],
    )
    .expect("bundle");
    let dec = aggregate_for_symbol(&sym("SPYUSDT"), &bundle, &verdict, &cfg, 0).expect("dec");
    let s_spy = sym("SPYUSDT");
    assert_eq!(
        allocate_portfolio(
            &[
                SymbolDecisionInput {
                    symbol: &s_spy,
                    cluster: AssetCluster::BroadIndex,
                    decision: &dec,
                },
                SymbolDecisionInput {
                    symbol: &s_spy,
                    cluster: AssetCluster::BroadIndex,
                    decision: &dec,
                },
            ],
            &cap_cfg
        ),
        Err(StrategyError::DuplicatePortfolioSymbol)
    );

    let other_ts = DecisionTime::from_micros(UtcMicros::from_micros(1_780_000_001_000_000));
    let other_verdict =
        RegimeVerdict::with_defaults(other_ts, MarketRegime::TrendingLowVol, 9_500).expect("ov");
    let other_bundle = SignalBundle::new(
        other_ts,
        close_ts(),
        BarInterval::H1,
        TradFiSession::RthLiquid,
        FundingCadence::Hours8,
        RegimeMetrics::neutral(),
        vec![],
        vec![],
    )
    .expect("ob");
    let dec2 = aggregate_for_symbol(&sym("QQQUSDT"), &other_bundle, &other_verdict, &cfg, 0)
        .expect("dec2");
    let s_qqq = sym("QQQUSDT");
    assert_eq!(
        allocate_portfolio(
            &[
                SymbolDecisionInput {
                    symbol: &s_spy,
                    cluster: AssetCluster::BroadIndex,
                    decision: &dec,
                },
                SymbolDecisionInput {
                    symbol: &s_qqq,
                    cluster: AssetCluster::BroadIndex,
                    decision: &dec2,
                },
            ],
            &cap_cfg
        ),
        Err(StrategyError::PortfolioTimestampMismatch {
            expected: d_ts(),
            found: other_ts,
        })
    );
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(128))]

    #[test]
    fn full_200_vote_permutation_invariance_antisymmetry_and_idempotency(
        alpha_scores in prop::collection::vec(-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE, ALPHA_SIGNAL_COUNT),
        rule_dampens in prop::collection::vec(0u16..=BPS_SCALE, RULE_SIGNAL_COUNT),
        veto_slot in prop::option::of(0usize..RULE_SIGNAL_COUNT),
        seed in any::<u64>(),
    ) {
        let cfg = AggregationConfig::tradfi_primary();
        let verdict = trending_verdict();
        let symbol = sym("NVDAUSDT");

        let votes: Vec<AlphaVote> = alpha_scores
            .iter()
            .enumerate()
            .map(|(i, &score)| {
                let fam = SignalFamily::ALPHA_FAMILIES[i % ALPHA_FAMILY_COUNT];
                let cluster = ((i / ALPHA_FAMILY_COUNT) % 4) as u8;
                AlphaVote::vote(SignalId::new(i as u16), fam, cluster, score).expect("vote")
            })
            .collect();
        let negated_votes: Vec<AlphaVote> = alpha_scores
            .iter()
            .enumerate()
            .map(|(i, &score)| {
                let fam = SignalFamily::ALPHA_FAMILIES[i % ALPHA_FAMILY_COUNT];
                let cluster = ((i / ALPHA_FAMILY_COUNT) % 4) as u8;
                AlphaVote::vote(SignalId::new(i as u16), fam, cluster, -score).expect("neg vote")
            })
            .collect();
        let rules: Vec<RuleOutput> = rule_dampens
            .iter()
            .enumerate()
            .map(|(i, &scale)| {
                let id = SignalId::new((ALPHA_SIGNAL_COUNT + i) as u16);
                if veto_slot == Some(i) {
                    RuleOutput::veto(id, VetoReason::GapShock)
                } else {
                    RuleOutput::dampen(id, scale, VetoReason::ExtendedHoursDampen).expect("dampen")
                }
            })
            .collect();

        let mut shuffled_votes = votes.clone();
        let mut shuffled_rules = rules.clone();
        deterministic_shuffle(&mut shuffled_votes, seed);
        deterministic_shuffle(&mut shuffled_rules, seed ^ 0x9e37_79b9_7f4a_7c15);

        let b1 = SignalBundle::new(
            d_ts(),
            close_ts(),
            BarInterval::H1,
            TradFiSession::RthLiquid,
            FundingCadence::Hours8,
            RegimeMetrics::neutral(),
            votes,
            rules.clone(),
        )
        .expect("b1");
        let b2 = SignalBundle::new(
            d_ts(),
            close_ts(),
            BarInterval::H1,
            TradFiSession::RthLiquid,
            FundingCadence::Hours8,
            RegimeMetrics::neutral(),
            shuffled_votes,
            shuffled_rules,
        )
        .expect("b2");
        let b_neg = SignalBundle::new(
            d_ts(),
            close_ts(),
            BarInterval::H1,
            TradFiSession::RthLiquid,
            FundingCadence::Hours8,
            RegimeMetrics::neutral(),
            negated_votes,
            rules,
        )
        .expect("b_neg");

        let d1 = aggregate_for_symbol(&symbol, &b1, &verdict, &cfg, 0).expect("d1");
        let d1_replay = aggregate_for_symbol(&symbol, &b1, &verdict, &cfg, 0).expect("replay");
        let d2 = aggregate_for_symbol(&symbol, &b2, &verdict, &cfg, 0).expect("d2");
        let d_neg = aggregate_for_symbol(&symbol, &b_neg, &verdict, &cfg, 0).expect("d_neg");
        let d_v2 = aggregate_with_version(ENGINE_VERSION + 1, &symbol, &b1, &verdict, &cfg, 0)
            .expect("d_v2");

        // Idempotency & permutation invariance
        prop_assert_eq!(&d1, &d1_replay);
        prop_assert_eq!(&d1, &d2);
        prop_assert_eq!(d1.decision_key(), d2.decision_key());
        prop_assert_ne!(d1.decision_key(), d_v2.decision_key());

        // Exact antisymmetry when prev == 0
        prop_assert_eq!(d1.target_ticks(), -d_neg.target_ticks());
        prop_assert_eq!(
            d1.attribution().raw_target_ticks,
            -d_neg.attribution().raw_target_ticks
        );
        prop_assert_eq!(
            d1.attribution().agreement_bps,
            d_neg.attribution().agreement_bps
        );

        // Bounds and veto dominance
        prop_assert!(d1.target_ticks().abs() <= cfg.max_target_ticks());
        prop_assert_eq!(d1.target_ticks(), d1.attribution().final_target_ticks);
        if veto_slot.is_some() {
            prop_assert!(d1.is_flat());
            prop_assert_eq!(d1.target_ticks(), 0);
        }
    }

    #[test]
    fn portfolio_cap_conservation_permutation_invariance_and_tight_net_caps(
        raw_targets in prop::collection::vec(
            (0usize..5, -SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE),
            1..16,
        ),
        crypto_gross in 0u16..=BPS_SCALE,
        crypto_net_pct in 0u16..=BPS_SCALE,
        eq_gross in 0u16..=BPS_SCALE,
        eq_net_pct in 0u16..=BPS_SCALE,
        comm_gross in 0u16..=BPS_SCALE,
        comm_net_pct in 0u16..=BPS_SCALE,
        broad_gross in 0u16..=BPS_SCALE,
        broad_net_pct in 0u16..=BPS_SCALE,
        seed in any::<u64>(),
    ) {
        let clusters = [
            AssetCluster::UsEquityBeta,
            AssetCluster::CryptoProxy,
            AssetCluster::PreciousMetals,
            AssetCluster::Energy,
            AssetCluster::BroadIndex,
        ];
        let crypto_net = ((u32::from(crypto_gross) * u32::from(crypto_net_pct)) / u32::from(BPS_SCALE)) as u16;
        let eq_net = ((u32::from(eq_gross) * u32::from(eq_net_pct)) / u32::from(BPS_SCALE)) as u16;
        let comm_net = ((u32::from(comm_gross) * u32::from(comm_net_pct)) / u32::from(BPS_SCALE)) as u16;
        let broad_net = ((u32::from(broad_gross) * u32::from(broad_net_pct)) / u32::from(BPS_SCALE)) as u16;

        let cap_cfg = PortfolioCapConfig::new(
            SIGNAL_SCORE_SCALE,
            crypto_gross,
            crypto_net,
            eq_gross,
            eq_net,
            comm_gross,
            comm_net,
            broad_gross,
            broad_net,
        )
        .expect("cap_cfg");

        let mut owned: Vec<(Symbol, AssetCluster, parangsae_strategies::StrategyDecision)> = raw_targets
            .iter()
            .enumerate()
            .map(|(i, &(cluster_idx, raw))| {
                let s = sym(&format!("SYM{i:02}USDT"));
                let attr = parangsae_strategies::DecisionAttribution {
                    family_scores: [None; 7],
                    family_active_counts: [0; 7],
                    total_active_votes: 0,
                    total_abstain_votes: 0,
                    active_family_count: 0,
                    active_weighted_families: 0,
                    agreement_bps: BPS_SCALE,
                    dampen_bps: BPS_SCALE,
                    vol_scale_bps: BPS_SCALE,
                    veto_signal_ids: Vec::new(),
                    veto_reasons: Vec::new(),
                    raw_target_ticks: raw,
                    candidate_target_ticks: raw,
                    final_target_ticks: raw,
                    transition: TransitionKind::Enter,
                    flat_reason: None,
                };
                let dec = parangsae_strategies::StrategyDecision::new(
                    [i as u8; 32],
                    d_ts(),
                    close_ts(),
                    BarInterval::H1,
                    TradFiSession::RthLiquid,
                    MarketRegime::TrendingLowVol,
                    raw,
                    raw != 0,
                    attr,
                )
                .expect("dec");
                (s, clusters[cluster_idx], dec)
            })
            .collect();

        let inputs1: Vec<SymbolDecisionInput<'_>> = owned
            .iter()
            .map(|(s, c, d)| SymbolDecisionInput {
                symbol: s,
                cluster: *c,
                decision: d,
            })
            .collect();
        let alloc1 = allocate_portfolio(&inputs1, &cap_cfg).expect("alloc1");

        deterministic_shuffle(&mut owned, seed);
        let inputs2: Vec<SymbolDecisionInput<'_>> = owned
            .iter()
            .map(|(s, c, d)| SymbolDecisionInput {
                symbol: s,
                cluster: *c,
                decision: d,
            })
            .collect();
        let alloc2 = allocate_portfolio(&inputs2, &cap_cfg).expect("alloc2");

        // Permutation invariance
        prop_assert_eq!(&alloc1, &alloc2);

        // Portfolio and per-cluster gross/net bounds strictly conserved
        prop_assert!(alloc1.total_gross_ticks <= alloc1.max_gross_ticks);
        for group in CapGroup::ALL {
            let exp = alloc1.exposure_for(group);
            prop_assert!(exp.gross_ticks <= exp.gross_cap_ticks);
            prop_assert!(exp.net_ticks.abs() <= exp.net_cap_ticks);
            prop_assert!(exp.net_ticks.abs() <= exp.gross_ticks);
        }

        // Conservative scaling & sign preservation
        let mut recomputed_gross: i64 = 0;
        let mut recomputed_net: i64 = 0;
        for t in &alloc1.targets {
            prop_assert!(t.allocated_target_ticks.abs() <= t.raw_target_ticks.abs());
            prop_assert!(
                t.allocated_target_ticks == 0
                    || t.allocated_target_ticks.signum() == t.raw_target_ticks.signum()
            );
            recomputed_gross += t.allocated_target_ticks.abs();
            recomputed_net += t.allocated_target_ticks;
        }
        prop_assert_eq!(recomputed_gross, alloc1.total_gross_ticks);
        prop_assert_eq!(recomputed_net, alloc1.total_net_ticks);
    }

    #[test]
    fn schmitt_chattering_suppression_below_deadband(
        noise in prop::collection::vec(-19_999_999i64..=19_999_999i64, 1..20),
    ) {
        let cfg = AggregationConfig::tradfi_primary();
        let verdict = trending_verdict();
        let mut prev = 0_i64;
        for score in noise {
            let bundle = SignalBundle::new(
                d_ts(),
                close_ts(),
                BarInterval::H1,
                TradFiSession::RthLiquid,
                FundingCadence::Hours8,
                RegimeMetrics::neutral(),
                vec![
                    AlphaVote::vote(SignalId::new(0), SignalFamily::RthTrendMomentum, 0, score)
                        .expect("v0"),
                    AlphaVote::vote(SignalId::new(54), SignalFamily::CrossAssetRelative, 0, score)
                        .expect("v2"),
                ],
                vec![],
            )
            .expect("bundle");
            let dec = aggregate(&bundle, &verdict, &cfg, prev).expect("agg");
            prop_assert!(!dec.accept());
            prop_assert_eq!(dec.target_ticks(), 0);
            prev = dec.target_ticks();
        }
    }
}
