//! Deterministic 4-stage pure fixed-point (`i128`) signal aggregator.
//!
//! Stages:
//! 1. Intra-family sub-cluster deduplication & family cap (`184 -> 7`).
//! 2. RuleFilter veto/dampen product & regime family weighting.
//! 3. Agreement-ratio conflict damping (`|N| * 10_000 / G`) & vol scaling.
//! 4. Single Schmitt-trigger deadband & hysteresis transition.

use parangsae_core::{
    MarketRegime, RegimePermission, RegimeVerdict, RuleAction, SignalBundle, SignalId, VetoReason,
    VoteValue, BPS_SCALE, SIGNAL_SCORE_SCALE,
};

use crate::config::{AggregationConfig, ALPHA_FAMILY_COUNT, MAX_SUBCLUSTERS_PER_FAMILY};
use crate::decision::{
    DecisionAttribution, DecisionFlatReason, StrategyDecision, StrategyError, TransitionKind,
};

const BPS_I128: i128 = BPS_SCALE as i128;

/// Aggregate a canonical [`SignalBundle`] under a [`RegimeVerdict`], [`AggregationConfig`],
/// and prior position target `prev_target_ticks`.
pub fn aggregate(
    bundle: &SignalBundle,
    verdict: &RegimeVerdict,
    config: &AggregationConfig,
    prev_target_ticks: i64,
) -> Result<StrategyDecision, StrategyError> {
    if bundle.decision_ts() != verdict.decision_ts() {
        return Err(StrategyError::DecisionTimestampMismatch {
            bundle_ts: bundle.decision_ts(),
            regime_ts: verdict.decision_ts(),
        });
    }
    if !(-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&prev_target_ticks) {
        return Err(StrategyError::PrevTargetOutOfRange(prev_target_ticks));
    }

    // Stage 1: Intra-family sub-cluster deduplication (`184 -> 7`).
    let mut cluster_sum = [[0_i128; MAX_SUBCLUSTERS_PER_FAMILY]; ALPHA_FAMILY_COUNT];
    let mut cluster_cnt = [[0_u16; MAX_SUBCLUSTERS_PER_FAMILY]; ALPHA_FAMILY_COUNT];
    let mut family_active_counts = [0_u16; ALPHA_FAMILY_COUNT];
    let mut total_active_votes: u16 = 0;
    let mut total_abstain_votes: u16 = 0;

    for vote in bundle.alpha_votes() {
        let Some(fam_idx) = vote.family().alpha_index() else {
            continue;
        };
        let c_idx = usize::from(vote.cluster_id());
        if c_idx >= MAX_SUBCLUSTERS_PER_FAMILY {
            return Err(StrategyError::SubclusterOutOfRange {
                id: vote.id(),
                cluster_id: vote.cluster_id(),
            });
        }
        match vote.value() {
            VoteValue::Vote(score_ticks) => {
                cluster_sum[fam_idx][c_idx] = cluster_sum[fam_idx][c_idx]
                    .checked_add(i128::from(score_ticks))
                    .ok_or(StrategyError::ArithmeticOverflow)?;
                cluster_cnt[fam_idx][c_idx] = cluster_cnt[fam_idx][c_idx]
                    .checked_add(1)
                    .ok_or(StrategyError::ArithmeticOverflow)?;
                family_active_counts[fam_idx] = family_active_counts[fam_idx]
                    .checked_add(1)
                    .ok_or(StrategyError::ArithmeticOverflow)?;
                total_active_votes = total_active_votes
                    .checked_add(1)
                    .ok_or(StrategyError::ArithmeticOverflow)?;
            }
            VoteValue::Abstain(_) => {
                total_abstain_votes = total_abstain_votes
                    .checked_add(1)
                    .ok_or(StrategyError::ArithmeticOverflow)?;
            }
        }
    }

    let family_cap = i128::from(config.family_cap_ticks());
    let mut family_scores_ticks = [0_i64; ALPHA_FAMILY_COUNT];
    let mut family_active = [false; ALPHA_FAMILY_COUNT];

    for fam_idx in 0..ALPHA_FAMILY_COUNT {
        let mut active_clusters: i128 = 0;
        let mut subcluster_total: i128 = 0;
        for c_idx in 0..MAX_SUBCLUSTERS_PER_FAMILY {
            let cnt = cluster_cnt[fam_idx][c_idx];
            if cnt == 0 {
                continue;
            }
            let s_c = cluster_sum[fam_idx][c_idx]
                .checked_div(i128::from(cnt))
                .ok_or(StrategyError::ArithmeticOverflow)?;
            subcluster_total = subcluster_total
                .checked_add(s_c)
                .ok_or(StrategyError::ArithmeticOverflow)?;
            active_clusters += 1;
        }
        if active_clusters > 0 {
            family_active[fam_idx] = true;
            let avg = subcluster_total
                .checked_div(active_clusters)
                .ok_or(StrategyError::ArithmeticOverflow)?;
            let clamped = avg.clamp(-family_cap, family_cap);
            family_scores_ticks[fam_idx] =
                i64::try_from(clamped).map_err(|_| StrategyError::ArithmeticOverflow)?;
        }
    }

    // Stage 2: RuleFilter Veto/Dampen & Regime Gating.
    let mut veto_signal_ids: Vec<SignalId> = Vec::new();
    let mut applied_vetoes: Vec<VetoReason> = Vec::new();
    let mut first_veto: Option<VetoReason> = None;
    let mut dampen_i128: i128 = BPS_I128;

    for rule in bundle.rule_outputs() {
        match rule.action() {
            RuleAction::Pass => {}
            RuleAction::Dampen { scale_bps, .. } => {
                dampen_i128 = dampen_i128
                    .checked_mul(i128::from(scale_bps))
                    .ok_or(StrategyError::ArithmeticOverflow)?
                    / BPS_I128;
            }
            RuleAction::Veto(reason) => {
                if first_veto.is_none() {
                    first_veto = Some(reason);
                }
                veto_signal_ids.push(rule.id());
                applied_vetoes.push(reason);
            }
        }
    }
    applied_vetoes.sort_unstable();
    applied_vetoes.dedup();
    let dampen_bps = u16::try_from(dampen_i128.clamp(0, BPS_I128))
        .map_err(|_| StrategyError::ArithmeticOverflow)?;
    let vol_scale_bps = verdict.vol_scale_bps();

    if let Some(reason) = first_veto {
        return build_forced_flat(
            bundle,
            verdict,
            prev_target_ticks,
            family_scores_ticks,
            family_active,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            0,
            0,
            0,
            vol_scale_bps,
            veto_signal_ids,
            applied_vetoes,
            DecisionFlatReason::RuleVeto(reason),
        );
    }

    if verdict.regime() == MarketRegime::SessionClosed
        || verdict.permission() == RegimePermission::StandDown
    {
        return build_forced_flat(
            bundle,
            verdict,
            prev_target_ticks,
            family_scores_ticks,
            family_active,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            0,
            0,
            dampen_bps,
            vol_scale_bps,
            veto_signal_ids,
            applied_vetoes,
            DecisionFlatReason::SessionClosed,
        );
    }

    if dampen_bps == 0 {
        return build_forced_flat(
            bundle,
            verdict,
            prev_target_ticks,
            family_scores_ticks,
            family_active,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            0,
            0,
            0,
            vol_scale_bps,
            veto_signal_ids,
            applied_vetoes,
            DecisionFlatReason::RuleDampenedToZero,
        );
    }

    let regime_weights = verdict.family_weights_bps();
    let mut active_weighted_families: u8 = 0;
    let mut net_u: i128 = 0;
    let mut gross_u: i128 = 0;
    let mut weight_sum: i128 = 0;

    for fam_idx in 0..ALPHA_FAMILY_COUNT {
        if !family_active[fam_idx] || regime_weights[fam_idx] == 0 {
            continue;
        }
        active_weighted_families += 1;
        let w_f = i128::from(regime_weights[fam_idx]);
        let u_f = i128::from(family_scores_ticks[fam_idx])
            .checked_mul(w_f)
            .ok_or(StrategyError::ArithmeticOverflow)?
            / BPS_I128;
        net_u = net_u
            .checked_add(u_f)
            .ok_or(StrategyError::ArithmeticOverflow)?;
        gross_u = gross_u
            .checked_add(u_f.abs())
            .ok_or(StrategyError::ArithmeticOverflow)?;
        weight_sum = weight_sum
            .checked_add(w_f)
            .ok_or(StrategyError::ArithmeticOverflow)?;
    }

    if active_weighted_families < config.min_active_families() {
        return build_forced_flat(
            bundle,
            verdict,
            prev_target_ticks,
            family_scores_ticks,
            family_active,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            active_weighted_families,
            0,
            dampen_bps,
            vol_scale_bps,
            veto_signal_ids,
            applied_vetoes,
            DecisionFlatReason::InsufficientFamilies,
        );
    }

    // Stage 3: Agreement-Ratio Conflict Damping & Vol Scaling.
    if gross_u == 0 || weight_sum == 0 {
        return build_forced_flat(
            bundle,
            verdict,
            prev_target_ticks,
            family_scores_ticks,
            family_active,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            active_weighted_families,
            0,
            dampen_bps,
            vol_scale_bps,
            veto_signal_ids,
            applied_vetoes,
            DecisionFlatReason::ZeroSignal,
        );
    }

    let agreement_i128 = net_u
        .abs()
        .checked_mul(BPS_I128)
        .ok_or(StrategyError::ArithmeticOverflow)?
        / gross_u;
    let agreement_bps = u16::try_from(agreement_i128.clamp(0, BPS_I128))
        .map_err(|_| StrategyError::ArithmeticOverflow)?;

    if agreement_bps < config.conflict_floor_bps() {
        return build_forced_flat(
            bundle,
            verdict,
            prev_target_ticks,
            family_scores_ticks,
            family_active,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            active_weighted_families,
            agreement_bps,
            dampen_bps,
            vol_scale_bps,
            veto_signal_ids,
            applied_vetoes,
            DecisionFlatReason::SignalConflict { agreement_bps },
        );
    }

    let r_raw = net_u
        .checked_mul(BPS_I128)
        .ok_or(StrategyError::ArithmeticOverflow)?
        / weight_sum;
    let r_damped = r_raw
        .checked_mul(i128::from(agreement_bps))
        .ok_or(StrategyError::ArithmeticOverflow)?
        / BPS_I128;
    let r_ruled = r_damped
        .checked_mul(i128::from(dampen_bps))
        .ok_or(StrategyError::ArithmeticOverflow)?
        / BPS_I128;
    let r_vol = r_ruled
        .checked_mul(i128::from(vol_scale_bps))
        .ok_or(StrategyError::ArithmeticOverflow)?
        / BPS_I128;
    let max_t = i128::from(config.max_target_ticks());
    let candidate_target_ticks =
        i64::try_from(r_vol.clamp(-max_t, max_t)).map_err(|_| StrategyError::ArithmeticOverflow)?;

    // Stage 4: Single Schmitt-Trigger Deadband & Hysteresis.
    let (target_ticks, accept, transition, flat_reason) =
        apply_schmitt_trigger(prev_target_ticks, candidate_target_ticks, config);

    let attribution = DecisionAttribution {
        family_scores_ticks,
        family_active,
        family_active_counts,
        total_active_votes,
        total_abstain_votes,
        active_weighted_families,
        agreement_bps,
        dampen_bps,
        vol_scale_bps,
        veto_signal_ids,
        applied_vetoes,
        candidate_target_ticks,
        transition,
        flat_reason,
    };

    StrategyDecision::new(
        bundle.decision_ts(),
        bundle.bar_close_time(),
        bundle.interval(),
        bundle.session(),
        verdict.regime(),
        target_ticks,
        accept,
        attribution,
    )
}

fn apply_schmitt_trigger(
    prev: i64,
    cand: i64,
    config: &AggregationConfig,
) -> (i64, bool, TransitionKind, Option<DecisionFlatReason>) {
    let entry = config.entry_deadband_ticks();
    let exit = config.exit_hysteresis_ticks();
    let delta = config.rebalance_delta_ticks();

    if prev == 0 {
        if cand.abs() < entry {
            (
                0,
                false,
                TransitionKind::HoldDeadband,
                Some(DecisionFlatReason::HoldDeadband),
            )
        } else {
            (cand, true, TransitionKind::Enter, None)
        }
    } else if prev.signum() != cand.signum() {
        if cand.abs() >= entry {
            (cand, true, TransitionKind::Flip, None)
        } else {
            (
                0,
                true,
                TransitionKind::ExitHysteresis,
                Some(DecisionFlatReason::ExitHysteresis),
            )
        }
    } else if cand.abs() < exit {
        (
            0,
            true,
            TransitionKind::ExitHysteresis,
            Some(DecisionFlatReason::ExitHysteresis),
        )
    } else if (cand - prev).abs() >= delta {
        (cand, true, TransitionKind::Resize, None)
    } else {
        (prev, false, TransitionKind::HoldHysteresis, None)
    }
}

#[allow(clippy::too_many_arguments)]
fn build_forced_flat(
    bundle: &SignalBundle,
    verdict: &RegimeVerdict,
    prev_target_ticks: i64,
    family_scores_ticks: [i64; ALPHA_FAMILY_COUNT],
    family_active: [bool; ALPHA_FAMILY_COUNT],
    family_active_counts: [u16; ALPHA_FAMILY_COUNT],
    total_active_votes: u16,
    total_abstain_votes: u16,
    active_weighted_families: u8,
    agreement_bps: u16,
    dampen_bps: u16,
    vol_scale_bps: u16,
    veto_signal_ids: Vec<SignalId>,
    applied_vetoes: Vec<VetoReason>,
    reason: DecisionFlatReason,
) -> Result<StrategyDecision, StrategyError> {
    let attribution = DecisionAttribution {
        family_scores_ticks,
        family_active,
        family_active_counts,
        total_active_votes,
        total_abstain_votes,
        active_weighted_families,
        agreement_bps,
        dampen_bps,
        vol_scale_bps,
        veto_signal_ids,
        applied_vetoes,
        candidate_target_ticks: 0,
        transition: TransitionKind::ForcedFlat,
        flat_reason: Some(reason),
    };
    StrategyDecision::new(
        bundle.decision_ts(),
        bundle.bar_close_time(),
        bundle.interval(),
        bundle.session(),
        verdict.regime(),
        0,
        prev_target_ticks != 0,
        attribution,
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use parangsae_core::{
        AlphaVote, BarInterval, DecisionTime, FundingCadence, MarketRegime, RegimeMetrics,
        RuleOutput, SignalFamily, SignalId, TradFiSession, UtcMicros, SIGNAL_SCORE_SCALE,
    };
    use proptest::prelude::*;

    fn decision_ts() -> DecisionTime {
        DecisionTime::from_micros(UtcMicros::from_micros(3_600_000_000))
    }

    fn close_ts() -> UtcMicros {
        UtcMicros::from_micros(3_599_999_000)
    }

    fn trending_verdict() -> RegimeVerdict {
        RegimeVerdict::with_defaults(decision_ts(), MarketRegime::TrendingLowVol, 9_000)
            .expect("valid trending verdict")
    }

    #[test]
    fn hard_veto_and_session_closed_always_force_flat() {
        let config = AggregationConfig::tradfi_primary();
        let votes = vec![
            AlphaVote::vote(
                SignalId::new(0),
                SignalFamily::RthTrendMomentum,
                0,
                SIGNAL_SCORE_SCALE,
            )
            .expect("vote"),
            AlphaVote::vote(
                SignalId::new(80),
                SignalFamily::FundingBasisCarry,
                0,
                SIGNAL_SCORE_SCALE,
            )
            .expect("vote"),
        ];

        let vetoed = SignalBundle::new(
            decision_ts(),
            close_ts(),
            BarInterval::H1,
            TradFiSession::SpecialDividendWindow,
            FundingCadence::Hours1SpecialDividend,
            RegimeMetrics::neutral(),
            votes.clone(),
            vec![RuleOutput::veto(
                SignalId::new(192),
                VetoReason::SpecialDividendWindow,
            )],
        )
        .expect("bundle");
        let dec = aggregate(&vetoed, &trending_verdict(), &config, 50_000_000).expect("aggregate");
        assert_eq!(dec.target_ticks(), 0);
        assert!(dec.accept());
        assert_eq!(
            dec.flat_reason(),
            Some(DecisionFlatReason::RuleVeto(
                VetoReason::SpecialDividendWindow
            ))
        );
        assert_eq!(dec.attribution().veto_signal_ids, vec![SignalId::new(192)]);

        let clean = SignalBundle::new(
            decision_ts(),
            close_ts(),
            BarInterval::H1,
            TradFiSession::UnderlyingClosed,
            FundingCadence::Hours8,
            RegimeMetrics::neutral(),
            votes,
            vec![RuleOutput::pass(SignalId::new(184))],
        )
        .expect("bundle");
        let closed =
            RegimeVerdict::with_defaults(decision_ts(), MarketRegime::SessionClosed, 10_000)
                .expect("closed");
        let dec2 = aggregate(&clean, &closed, &config, 0).expect("aggregate");
        assert_eq!(dec2.target_ticks(), 0);
        assert!(!dec2.accept());
        assert_eq!(dec2.flat_reason(), Some(DecisionFlatReason::SessionClosed));
    }

    #[test]
    fn schmitt_trigger_suppresses_chattering_and_conflict_forces_flat() {
        let config = AggregationConfig::tradfi_primary();
        // Sub-deadband candidate (0.10 < 0.20) from flat -> HoldDeadband, accept=false.
        let small = SignalBundle::new(
            decision_ts(),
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
                    10_000_000,
                )
                .expect("vote"),
                AlphaVote::vote(
                    SignalId::new(54),
                    SignalFamily::CrossAssetRelative,
                    0,
                    10_000_000,
                )
                .expect("vote"),
            ],
            vec![],
        )
        .expect("bundle");
        let dec = aggregate(&small, &trending_verdict(), &config, 0).expect("aggregate");
        assert_eq!(dec.target_ticks(), 0);
        assert!(!dec.accept());
        assert_eq!(dec.flat_reason(), Some(DecisionFlatReason::HoldDeadband));

        // Opposing families (agreement_bps == 0 < 3_000) -> Flat(SignalConflict).
        let conflict = SignalBundle::new(
            decision_ts(),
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
                    80_000_000,
                )
                .expect("vote"),
                AlphaVote::vote(
                    SignalId::new(54),
                    SignalFamily::CrossAssetRelative,
                    0,
                    -80_000_000,
                )
                .expect("vote"),
            ],
            vec![],
        )
        .expect("bundle");
        let dec_c = aggregate(&conflict, &trending_verdict(), &config, 0).expect("aggregate");
        assert_eq!(dec_c.target_ticks(), 0);
        assert_eq!(
            dec_c.flat_reason(),
            Some(DecisionFlatReason::SignalConflict { agreement_bps: 0 })
        );
    }

    #[test]
    fn decision_timestamp_mismatch_is_rejected() {
        let config = AggregationConfig::tradfi_primary();
        let bundle = SignalBundle::new(
            decision_ts(),
            close_ts(),
            BarInterval::H1,
            TradFiSession::RthLiquid,
            FundingCadence::Hours8,
            RegimeMetrics::neutral(),
            vec![],
            vec![],
        )
        .expect("bundle");
        let other = DecisionTime::from_micros(UtcMicros::from_micros(7_200_000_000));
        let verdict = RegimeVerdict::with_defaults(other, MarketRegime::TrendingLowVol, 8_000)
            .expect("verdict");
        assert_eq!(
            aggregate(&bundle, &verdict, &config, 0),
            Err(StrategyError::DecisionTimestampMismatch {
                bundle_ts: decision_ts(),
                regime_ts: other,
            })
        );
    }

    proptest! {
        #![proptest_config(ProptestConfig::with_cases(128))]

        #[test]
        fn aggregation_is_permutation_invariant_antisymmetric_and_bounded(
            scores in prop::collection::vec(
                (0usize..7, 0u8..4, -SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE),
                1..48,
            ),
            dampen_bps in 0u16..=BPS_SCALE,
            has_veto in any::<bool>(),
        ) {
            let config = AggregationConfig::tradfi_primary();
            let votes: Vec<AlphaVote> = scores
                .iter()
                .enumerate()
                .map(|(i, &(fam_idx, cluster_id, score))| {
                    AlphaVote::vote(
                        SignalId::new(i as u16),
                        SignalFamily::ALPHA_FAMILIES[fam_idx],
                        cluster_id,
                        score,
                    )
                    .expect("vote")
                })
                .collect();
            let negated: Vec<AlphaVote> = scores
                .iter()
                .enumerate()
                .map(|(i, &(fam_idx, cluster_id, score))| {
                    AlphaVote::vote(
                        SignalId::new(i as u16),
                        SignalFamily::ALPHA_FAMILIES[fam_idx],
                        cluster_id,
                        -score,
                    )
                    .expect("vote")
                })
                .collect();
            let mut reversed = votes.clone();
            reversed.reverse();

            let mut rules = vec![
                RuleOutput::dampen(SignalId::new(185), dampen_bps, VetoReason::ExtendedHoursDampen)
                    .expect("dampen"),
            ];
            if has_veto {
                rules.push(RuleOutput::veto(
                    SignalId::new(193),
                    VetoReason::IlliquidBar,
                ));
            }
            let mut rev_rules = rules.clone();
            rev_rules.reverse();

            let b1 = SignalBundle::new(
                decision_ts(),
                close_ts(),
                BarInterval::H1,
                TradFiSession::RthLiquid,
                FundingCadence::Hours4,
                RegimeMetrics::neutral(),
                votes,
                rules.clone(),
            )
            .expect("b1");
            let b2 = SignalBundle::new(
                decision_ts(),
                close_ts(),
                BarInterval::H1,
                TradFiSession::RthLiquid,
                FundingCadence::Hours4,
                RegimeMetrics::neutral(),
                reversed,
                rev_rules,
            )
            .expect("b2");
            let b_neg = SignalBundle::new(
                decision_ts(),
                close_ts(),
                BarInterval::H1,
                TradFiSession::RthLiquid,
                FundingCadence::Hours4,
                RegimeMetrics::neutral(),
                negated,
                rules,
            )
            .expect("b_neg");

            let verdict = trending_verdict();
            let d1 = aggregate(&b1, &verdict, &config, 0).expect("d1");
            let d2 = aggregate(&b2, &verdict, &config, 0).expect("d2");
            let d_neg = aggregate(&b_neg, &verdict, &config, 0).expect("d_neg");

            prop_assert_eq!(&d1, &d2);
            prop_assert_eq!(d1.target_ticks(), -d_neg.target_ticks());
            prop_assert!(d1.target_ticks().abs() <= config.max_target_ticks());
            if has_veto {
                prop_assert_eq!(d1.target_ticks(), 0);
            }
        }
    }
}
