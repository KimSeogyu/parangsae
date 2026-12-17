//! The 20 reusable `KernelKind` mathematical and rule primitives for the 200-signal catalog.
//!
//! Every numerical kernel operates in O(1) over [`FeatureSlab`] using `libm` soft-floats
//! exclusively. Alpha kernels emit [`AlphaVote`] (`Vote(i64)` or `Abstain(AbstainReason)`);
//! [`KernelKind::RuleGuard`] emits [`RuleOutput`] exclusively.

pub(crate) mod cross_asset;
pub(crate) mod flow_event;
pub(crate) mod funding_basis;
pub(crate) mod mean_rev;
pub(crate) mod rules;
pub(crate) mod session_micro;
pub(crate) mod trend;
pub(crate) mod vol;

use parangsae_core::{AbstainReason, AlphaVote, RuleOutput, SignalFamily, SignalId, VetoReason};

use crate::slab::FeatureSlab;
use crate::target::Target;

pub(crate) const EPS: f64 = 1e-12;

/// The 20 exact mathematical and rule primitives covering all 200 Binance TradFi signals.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum KernelKind {
    // Family 0: RthTrendMomentum
    TsmomVolScaled,
    EmaDemaCross,
    ChannelBreakout,
    FfdSlope,
    // Family 1: VolatilityRegime
    VolRatioBreakout,
    EfficiencyRegimeDrift,
    // Family 2: CrossAssetRelative
    BetaResidualDrift,
    PairSpreadZ,
    CrossSectionalRank,
    // Family 3: FundingBasisCarry
    FundingCarryNormalized,
    ActiveFundingZ,
    BasisPremiumImpulse,
    // Family 4: TradFiSessionMicro
    SessionOpenCloseDrift,
    GapMagnitudeFill,
    // Family 5: VolumeFlowEvent
    TakerFlowImbalance,
    ObvVwapDeviation,
    DirectionalChangeEvent,
    // Family 6: RegimeMeanReversion
    RegimeGatedMeanRev,
    FailedBreakoutFade,
    // Family 7: RuleFilter (RuleOutput ONLY)
    RuleGuard,
}

impl KernelKind {
    pub const ALL: [Self; 20] = [
        Self::TsmomVolScaled,
        Self::EmaDemaCross,
        Self::ChannelBreakout,
        Self::FfdSlope,
        Self::VolRatioBreakout,
        Self::EfficiencyRegimeDrift,
        Self::BetaResidualDrift,
        Self::PairSpreadZ,
        Self::CrossSectionalRank,
        Self::FundingCarryNormalized,
        Self::ActiveFundingZ,
        Self::BasisPremiumImpulse,
        Self::SessionOpenCloseDrift,
        Self::GapMagnitudeFill,
        Self::TakerFlowImbalance,
        Self::ObvVwapDeviation,
        Self::DirectionalChangeEvent,
        Self::RegimeGatedMeanRev,
        Self::FailedBreakoutFade,
        Self::RuleGuard,
    ];

    pub const fn is_rule(self) -> bool {
        matches!(self, Self::RuleGuard)
    }
}

/// Internal raw kernel result before fixed-point quantization at the crate boundary.
#[derive(Clone, Copy, Debug)]
pub(crate) enum RawAlpha {
    Score(f64),
    Abstain(AbstainReason),
}

pub(crate) fn sign_nonzero(x: f64) -> f64 {
    if x > EPS {
        1.0
    } else if x < -EPS {
        -1.0
    } else {
        0.0
    }
}

/// Evaluate one alpha generator (`SignalId(0)..=SignalId(183)`) via exhaustive `KernelKind` dispatch.
///
/// Any non-finite `f64` maps strictly to `Abstain(AbstainReason::InvalidFeature)` — never `0.0`.
pub(crate) fn eval_alpha_kernel(
    id: SignalId,
    family: SignalFamily,
    cluster_id: u8,
    kernel: KernelKind,
    variant: u8,
    slab: &FeatureSlab,
) -> AlphaVote {
    let raw = match kernel {
        KernelKind::TsmomVolScaled => trend::eval_tsmom_vol_scaled(slab, variant),
        KernelKind::EmaDemaCross => trend::eval_ema_dema_cross(slab, variant),
        KernelKind::ChannelBreakout => trend::eval_channel_breakout(slab, variant),
        KernelKind::FfdSlope => trend::eval_ffd_slope(slab, variant),
        KernelKind::VolRatioBreakout => vol::eval_vol_ratio_breakout(slab, variant),
        KernelKind::EfficiencyRegimeDrift => vol::eval_efficiency_regime_drift(slab, variant),
        KernelKind::BetaResidualDrift => cross_asset::eval_beta_residual_drift(slab, variant),
        KernelKind::PairSpreadZ => cross_asset::eval_pair_spread_z(slab, variant),
        KernelKind::CrossSectionalRank => cross_asset::eval_cross_sectional_rank(slab, variant),
        KernelKind::FundingCarryNormalized => {
            funding_basis::eval_funding_carry_normalized(slab, variant)
        }
        KernelKind::ActiveFundingZ => funding_basis::eval_active_funding_z(slab, variant),
        KernelKind::BasisPremiumImpulse => funding_basis::eval_basis_premium_impulse(slab, variant),
        KernelKind::SessionOpenCloseDrift => {
            session_micro::eval_session_open_close_drift(slab, variant)
        }
        KernelKind::GapMagnitudeFill => session_micro::eval_gap_magnitude_fill(slab, variant),
        KernelKind::TakerFlowImbalance => flow_event::eval_taker_flow_imbalance(slab, variant),
        KernelKind::ObvVwapDeviation => flow_event::eval_obv_vwap_deviation(slab, variant),
        KernelKind::DirectionalChangeEvent => {
            flow_event::eval_directional_change_event(slab, variant)
        }
        KernelKind::RegimeGatedMeanRev => mean_rev::eval_regime_gated_mean_rev(slab, variant),
        KernelKind::FailedBreakoutFade => mean_rev::eval_failed_breakout_fade(slab, variant),
        KernelKind::RuleGuard => RawAlpha::Abstain(AbstainReason::InvalidFeature),
    };

    quantize_alpha(id, family, cluster_id, raw)
}

/// Evaluate one Family 7 `RuleFilter` generator (`SignalId(184)..=SignalId(199)`).
pub(crate) fn eval_rule_kernel(
    id: SignalId,
    kernel: KernelKind,
    variant: u8,
    slab: &FeatureSlab,
) -> RuleOutput {
    match kernel {
        KernelKind::RuleGuard => rules::eval_rule_guard(id, variant, slab),
        // Exhaustive match without `_`: non-rule kernels cannot produce a rule Pass.
        KernelKind::TsmomVolScaled
        | KernelKind::EmaDemaCross
        | KernelKind::ChannelBreakout
        | KernelKind::FfdSlope
        | KernelKind::VolRatioBreakout
        | KernelKind::EfficiencyRegimeDrift
        | KernelKind::BetaResidualDrift
        | KernelKind::PairSpreadZ
        | KernelKind::CrossSectionalRank
        | KernelKind::FundingCarryNormalized
        | KernelKind::ActiveFundingZ
        | KernelKind::BasisPremiumImpulse
        | KernelKind::SessionOpenCloseDrift
        | KernelKind::GapMagnitudeFill
        | KernelKind::TakerFlowImbalance
        | KernelKind::ObvVwapDeviation
        | KernelKind::DirectionalChangeEvent
        | KernelKind::RegimeGatedMeanRev
        | KernelKind::FailedBreakoutFade => RuleOutput::veto(id, VetoReason::ExcludedInstrument),
    }
}

fn quantize_alpha(id: SignalId, family: SignalFamily, cluster_id: u8, raw: RawAlpha) -> AlphaVote {
    match raw {
        RawAlpha::Abstain(reason) => make_abstain(id, family, cluster_id, reason),
        RawAlpha::Score(val) => {
            if !val.is_finite() {
                return make_abstain(id, family, cluster_id, AbstainReason::InvalidFeature);
            }
            match Target::from_f64(val) {
                Ok(target) => match AlphaVote::vote(id, family, cluster_id, target.ticks()) {
                    Ok(vote) => vote,
                    Err(_) => make_abstain(id, family, cluster_id, AbstainReason::InvalidFeature),
                },
                Err(_) => make_abstain(id, family, cluster_id, AbstainReason::InvalidFeature),
            }
        }
    }
}

fn make_abstain(
    id: SignalId,
    family: SignalFamily,
    cluster_id: u8,
    reason: AbstainReason,
) -> AlphaVote {
    match AlphaVote::abstain(id, family, cluster_id, reason) {
        Ok(vote) => vote,
        Err(_) => unreachable!("alpha family enforced by REGISTRY"),
    }
}
