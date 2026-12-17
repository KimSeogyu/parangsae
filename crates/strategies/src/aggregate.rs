//! Deterministic 4-stage pure fixed-point (`i128`) signal aggregator.
//!
//! Stages:
//! 1. Intra-family sub-cluster deduplication & family cap (`184 -> 7`).
//! 2. RuleFilter veto/dampen product & regime family weighting.
//! 3. Agreement-ratio conflict damping (`|N| * 10_000 / G`) & vol scaling.
//! 4. Single Schmitt-trigger deadband, hysteresis, and `ReduceOnly` cap enforcement.

use parangsae_core::{
    MarketRegime, RegimePermission, RegimeVerdict, RuleAction, SignalBundle, SignalId, Symbol,
    VetoReason, VoteValue, BPS_SCALE, SIGNAL_SCORE_SCALE,
};

use crate::config::{AggregationConfig, ALPHA_FAMILY_COUNT, MAX_SUBCLUSTERS_PER_FAMILY};
use crate::decision::{
    DecisionAttribution, DecisionFlatReason, StrategyDecision, StrategyError, TransitionKind,
};
use crate::key::{compute_decision_key, ENGINE_VERSION};

const BPS_I128: i128 = BPS_SCALE as i128;

/// Aggregate a canonical [`SignalBundle`] under a [`RegimeVerdict`], [`AggregationConfig`],
/// and prior position target `prev_target_ticks` without binding a symbol name.
///
/// Multi-symbol callers should prefer [`aggregate_for_symbol`] so `decision_key`
/// uniquely binds the instrument symbol.
pub fn aggregate(
    bundle: &SignalBundle,
    verdict: &RegimeVerdict,
    config: &AggregationConfig,
    prev_target_ticks: i64,
) -> Result<StrategyDecision, StrategyError> {
    aggregate_inner(
        ENGINE_VERSION,
        "",
        bundle,
        verdict,
        config,
        prev_target_ticks,
    )
}

/// Aggregate a canonical [`SignalBundle`] for a specific [`Symbol`], deriving a deterministic
/// SHA-256 `decision_key` over `(ENGINE_VERSION, symbol, decision_ts, bar_close_time, config_id)`.
pub fn aggregate_for_symbol(
    symbol: &Symbol,
    bundle: &SignalBundle,
    verdict: &RegimeVerdict,
    config: &AggregationConfig,
    prev_target_ticks: i64,
) -> Result<StrategyDecision, StrategyError> {
    aggregate_inner(
        ENGINE_VERSION,
        symbol.as_str(),
        bundle,
        verdict,
        config,
        prev_target_ticks,
    )
}

/// Aggregate with an explicit `engine_version` bound into `decision_key`.
pub fn aggregate_with_version(
    engine_version: u32,
    symbol: &Symbol,
    bundle: &SignalBundle,
    verdict: &RegimeVerdict,
    config: &AggregationConfig,
    prev_target_ticks: i64,
) -> Result<StrategyDecision, StrategyError> {
    aggregate_inner(
        engine_version,
        symbol.as_str(),
        bundle,
        verdict,
        config,
        prev_target_ticks,
    )
}

fn aggregate_inner(
    engine_version: u32,
    symbol: &str,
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

    let decision_key = compute_decision_key(
        engine_version,
        symbol,
        bundle.decision_ts(),
        bundle.bar_close_time(),
        config.config_id(),
    );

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
    let mut family_scores: [Option<i64>; ALPHA_FAMILY_COUNT] = [None; ALPHA_FAMILY_COUNT];
    let mut active_family_count: u8 = 0;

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
            active_family_count += 1;
            let avg = subcluster_total
                .checked_div(active_clusters)
                .ok_or(StrategyError::ArithmeticOverflow)?;
            let clamped = avg.clamp(-family_cap, family_cap);
            let score = i64::try_from(clamped).map_err(|_| StrategyError::ArithmeticOverflow)?;
            family_scores[fam_idx] = Some(score);
        }
    }

    // Stage 2: RuleFilter Veto/Dampen & Regime Gating.
    let mut veto_signal_ids: Vec<SignalId> = Vec::new();
    let mut veto_reasons: Vec<VetoReason> = Vec::new();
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
                veto_reasons.push(reason);
            }
        }
    }
    veto_reasons.sort_unstable();
    veto_reasons.dedup();
    let dampen_bps = u16::try_from(dampen_i128.clamp(0, BPS_I128))
        .map_err(|_| StrategyError::ArithmeticOverflow)?;
    let vol_scale_bps = verdict.vol_scale_bps();

    if let Some(reason) = first_veto {
        return build_forced_flat(
            decision_key,
            bundle,
            verdict,
            prev_target_ticks,
            family_scores,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            active_family_count,
            0,
            0,
            0,
            vol_scale_bps,
            veto_signal_ids,
            veto_reasons,
            DecisionFlatReason::RuleVeto(reason),
        );
    }

    if verdict.regime() == MarketRegime::SessionClosed {
        return build_forced_flat(
            decision_key,
            bundle,
            verdict,
            prev_target_ticks,
            family_scores,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            active_family_count,
            0,
            0,
            dampen_bps,
            vol_scale_bps,
            veto_signal_ids,
            veto_reasons,
            DecisionFlatReason::SessionClosed,
        );
    }

    if verdict.permission() == RegimePermission::StandDown {
        return build_forced_flat(
            decision_key,
            bundle,
            verdict,
            prev_target_ticks,
            family_scores,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            active_family_count,
            0,
            0,
            dampen_bps,
            vol_scale_bps,
            veto_signal_ids,
            veto_reasons,
            DecisionFlatReason::RegimeStandDown,
        );
    }

    if dampen_bps == 0 {
        return build_forced_flat(
            decision_key,
            bundle,
            verdict,
            prev_target_ticks,
            family_scores,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            active_family_count,
            0,
            0,
            0,
            vol_scale_bps,
            veto_signal_ids,
            veto_reasons,
            DecisionFlatReason::RuleDampenedToZero,
        );
    }

    let regime_weights = verdict.family_weights_bps();
    let mut active_weighted_families: u8 = 0;
    let mut net_u: i128 = 0;
    let mut gross_u: i128 = 0;
    let mut weight_sum: i128 = 0;

    for fam_idx in 0..ALPHA_FAMILY_COUNT {
        let Some(score_ticks) = family_scores[fam_idx] else {
            continue;
        };
        if regime_weights[fam_idx] == 0 {
            continue;
        }
        active_weighted_families += 1;
        let w_f = i128::from(regime_weights[fam_idx]);
        let u_f = i128::from(score_ticks)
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
            decision_key,
            bundle,
            verdict,
            prev_target_ticks,
            family_scores,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            active_family_count,
            active_weighted_families,
            0,
            dampen_bps,
            vol_scale_bps,
            veto_signal_ids,
            veto_reasons,
            DecisionFlatReason::InsufficientFamilies,
        );
    }

    // Stage 3: Agreement-Ratio Conflict Damping & Vol Scaling.
    if gross_u == 0 || weight_sum == 0 {
        return build_forced_flat(
            decision_key,
            bundle,
            verdict,
            prev_target_ticks,
            family_scores,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            active_family_count,
            active_weighted_families,
            0,
            dampen_bps,
            vol_scale_bps,
            veto_signal_ids,
            veto_reasons,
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
            decision_key,
            bundle,
            verdict,
            prev_target_ticks,
            family_scores,
            family_active_counts,
            total_active_votes,
            total_abstain_votes,
            active_family_count,
            active_weighted_families,
            agreement_bps,
            dampen_bps,
            vol_scale_bps,
            veto_signal_ids,
            veto_reasons,
            DecisionFlatReason::SignalConflict { agreement_bps },
        );
    }

    let r_raw = net_u
        .checked_mul(BPS_I128)
        .ok_or(StrategyError::ArithmeticOverflow)?
        / weight_sum;
    let raw_target_ticks = i64::try_from(r_raw.clamp(
        -i128::from(SIGNAL_SCORE_SCALE),
        i128::from(SIGNAL_SCORE_SCALE),
    ))
    .map_err(|_| StrategyError::ArithmeticOverflow)?;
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

    // Stage 4: Single Schmitt-Trigger Deadband, Hysteresis & ReduceOnly Exposure Cap.
    let (mut target_ticks, mut accept, mut transition, mut flat_reason) =
        apply_schmitt_trigger(prev_target_ticks, candidate_target_ticks, config);

    if let RegimePermission::ReduceOnly { max_exposure_bps } = verdict.permission() {
        let max_allowed = i64::try_from(
            (i128::from(config.max_target_ticks()) * i128::from(max_exposure_bps)) / BPS_I128,
        )
        .map_err(|_| StrategyError::ArithmeticOverflow)?;
        if target_ticks.abs() > max_allowed {
            let capped = target_ticks.signum() * max_allowed;
            if capped.abs() < config.exit_hysteresis_ticks() {
                target_ticks = 0;
                accept = prev_target_ticks != 0;
                transition = TransitionKind::ExitHysteresis;
                flat_reason = Some(DecisionFlatReason::ExitHysteresis);
            } else {
                target_ticks = capped;
                accept = capped != prev_target_ticks;
                transition = TransitionKind::Resize;
                flat_reason = None;
            }
        }
    }

    let attribution = DecisionAttribution {
        family_scores,
        family_active_counts,
        total_active_votes,
        total_abstain_votes,
        active_family_count,
        active_weighted_families,
        agreement_bps,
        dampen_bps,
        vol_scale_bps,
        veto_signal_ids,
        veto_reasons,
        raw_target_ticks,
        candidate_target_ticks,
        final_target_ticks: target_ticks,
        transition,
        flat_reason,
    };

    StrategyDecision::new(
        decision_key,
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
    decision_key: [u8; 32],
    bundle: &SignalBundle,
    verdict: &RegimeVerdict,
    prev_target_ticks: i64,
    family_scores: [Option<i64>; ALPHA_FAMILY_COUNT],
    family_active_counts: [u16; ALPHA_FAMILY_COUNT],
    total_active_votes: u16,
    total_abstain_votes: u16,
    active_family_count: u8,
    active_weighted_families: u8,
    agreement_bps: u16,
    dampen_bps: u16,
    vol_scale_bps: u16,
    veto_signal_ids: Vec<SignalId>,
    veto_reasons: Vec<VetoReason>,
    reason: DecisionFlatReason,
) -> Result<StrategyDecision, StrategyError> {
    let attribution = DecisionAttribution {
        family_scores,
        family_active_counts,
        total_active_votes,
        total_abstain_votes,
        active_family_count,
        active_weighted_families,
        agreement_bps,
        dampen_bps,
        vol_scale_bps,
        veto_signal_ids,
        veto_reasons,
        raw_target_ticks: 0,
        candidate_target_ticks: 0,
        final_target_ticks: 0,
        transition: TransitionKind::ForcedFlat,
        flat_reason: Some(reason),
    };
    StrategyDecision::new(
        decision_key,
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

#[cfg(kani)]
mod proofs {
    use super::*;
    use parangsae_core::{
        AlphaVote, BarInterval, DecisionTime, FundingCadence, RegimeMetrics, RuleOutput,
        SignalFamily, TradFiSession, UtcMicros, ALPHA_SIGNAL_COUNT,
    };

    #[kani::proof]
    #[kani::unwind(192)]
    fn kani_aggregate_no_overflow_and_bounded() {
        let sign_pos: bool = kani::any();
        let all_same_cluster: bool = kani::any();
        let dampen_bps: u16 = kani::any();
        let vol_scale_bps: u16 = kani::any();
        let prev_target: i64 = kani::any();
        kani::assume(dampen_bps <= BPS_SCALE);
        kani::assume(vol_scale_bps <= BPS_SCALE);
        kani::assume((-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&prev_target));

        let score = if sign_pos {
            SIGNAL_SCORE_SCALE
        } else {
            -SIGNAL_SCORE_SCALE
        };
        let d_ts = DecisionTime::from_micros(UtcMicros::from_micros(3_600_000_000));
        let close_ts = UtcMicros::from_micros(3_599_999_000);

        let mut votes = Vec::with_capacity(ALPHA_SIGNAL_COUNT);
        let mut idx: usize = 0;
        while idx < ALPHA_SIGNAL_COUNT {
            let fam = if all_same_cluster {
                SignalFamily::ALPHA_FAMILIES[0]
            } else {
                SignalFamily::ALPHA_FAMILIES[idx % ALPHA_FAMILY_COUNT]
            };
            let cluster = if all_same_cluster { 0 } else { (idx % 4) as u8 };
            votes.push(
                AlphaVote::vote(SignalId::new(idx as u16), fam, cluster, score).expect("vote"),
            );
            idx += 1;
        }
        let rules = vec![RuleOutput::dampen(
            SignalId::new(185),
            dampen_bps,
            VetoReason::ExtendedHoursDampen,
        )
        .expect("dampen")];
        let bundle = SignalBundle::new(
            d_ts,
            close_ts,
            BarInterval::H1,
            TradFiSession::RthLiquid,
            FundingCadence::Hours8,
            RegimeMetrics::neutral(),
            votes,
            rules,
        )
        .expect("bundle");

        let verdict = RegimeVerdict::new(
            d_ts,
            MarketRegime::TrendingLowVol,
            RegimePermission::Allow,
            MarketRegime::TrendingLowVol.default_family_weights_bps(),
            vol_scale_bps,
            BPS_SCALE,
        )
        .expect("verdict");
        let cfg = AggregationConfig::tradfi_primary();
        let dec = aggregate(&bundle, &verdict, &cfg, prev_target).expect("aggregate no overflow");
        assert!(dec.target_ticks().abs() <= SIGNAL_SCORE_SCALE);
        assert_eq!(dec.target_ticks(), dec.attribution().final_target_ticks);
    }

    #[kani::proof]
    #[kani::unwind(72)]
    fn kani_veto_and_standdown_always_flat() {
        let s0: i64 = kani::any();
        let s1: i64 = kani::any();
        let prev_target: i64 = kani::any();
        let use_veto: bool = kani::any();
        kani::assume((-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&s0));
        kani::assume((-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&s1));
        kani::assume((-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&prev_target));

        let d_ts = DecisionTime::from_micros(UtcMicros::from_micros(3_600_000_000));
        let close_ts = UtcMicros::from_micros(3_599_999_000);
        let votes = vec![
            AlphaVote::vote(SignalId::new(0), SignalFamily::RthTrendMomentum, 0, s0).expect("v0"),
            AlphaVote::vote(SignalId::new(54), SignalFamily::CrossAssetRelative, 0, s1)
                .expect("v1"),
        ];
        let rules = if use_veto {
            vec![RuleOutput::veto(
                SignalId::new(184),
                VetoReason::UnderlyingClosed,
            )]
        } else {
            vec![RuleOutput::pass(SignalId::new(184))]
        };
        let bundle = SignalBundle::new(
            d_ts,
            close_ts,
            BarInterval::H1,
            TradFiSession::RthLiquid,
            FundingCadence::Hours8,
            RegimeMetrics::neutral(),
            votes,
            rules,
        )
        .expect("bundle");

        let verdict = if use_veto {
            RegimeVerdict::with_defaults(d_ts, MarketRegime::TrendingLowVol, BPS_SCALE)
                .expect("allow verdict")
        } else {
            RegimeVerdict::new(
                d_ts,
                MarketRegime::StressCrisis,
                RegimePermission::StandDown,
                [0; 7],
                0,
                BPS_SCALE,
            )
            .expect("standdown verdict")
        };

        let cfg = AggregationConfig::tradfi_primary();
        let dec = aggregate(&bundle, &verdict, &cfg, prev_target).expect("aggregate");
        assert!(dec.is_flat());
        assert_eq!(dec.target_ticks(), 0);
    }

    #[kani::proof]
    #[kani::unwind(72)]
    fn kani_conflict_floor_enforced() {
        let s0: i64 = kani::any();
        let s1: i64 = kani::any();
        let floor_bps: u16 = kani::any();
        let prev_target: i64 = kani::any();
        kani::assume((1..=SIGNAL_SCORE_SCALE).contains(&s0));
        kani::assume((-SIGNAL_SCORE_SCALE..=-1).contains(&s1));
        kani::assume((1..=BPS_SCALE).contains(&floor_bps));
        kani::assume((-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&prev_target));

        let net = (i128::from(s0) + i128::from(s1)).abs();
        let gross = i128::from(s0).abs() + i128::from(s1).abs();
        let agreement_bps = ((net * BPS_I128) / gross) as u16;
        kani::assume(agreement_bps < floor_bps);

        let d_ts = DecisionTime::from_micros(UtcMicros::from_micros(3_600_000_000));
        let close_ts = UtcMicros::from_micros(3_599_999_000);
        let votes = vec![
            AlphaVote::vote(SignalId::new(0), SignalFamily::RthTrendMomentum, 0, s0).expect("v0"),
            AlphaVote::vote(SignalId::new(54), SignalFamily::CrossAssetRelative, 0, s1)
                .expect("v1"),
        ];
        let bundle = SignalBundle::new(
            d_ts,
            close_ts,
            BarInterval::H1,
            TradFiSession::RthLiquid,
            FundingCadence::Hours8,
            RegimeMetrics::neutral(),
            votes,
            vec![],
        )
        .expect("bundle");

        // Equal weights on F0 and F2 (both 10_000 bps in TrendingLowVol).
        let verdict = RegimeVerdict::with_defaults(d_ts, MarketRegime::TrendingLowVol, BPS_SCALE)
            .expect("verdict");
        let cfg = AggregationConfig::new(
            20_000_000,
            10_000_000,
            15_000_000,
            floor_bps,
            2,
            SIGNAL_SCORE_SCALE,
            SIGNAL_SCORE_SCALE,
        )
        .expect("cfg");

        let dec = aggregate(&bundle, &verdict, &cfg, prev_target).expect("aggregate");
        assert!(dec.is_flat());
        assert_eq!(dec.target_ticks(), 0);
        assert_eq!(
            dec.flat_reason(),
            Some(DecisionFlatReason::SignalConflict { agreement_bps })
        );
    }
}
