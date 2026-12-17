//! Pure fixed-point strategy decision, attribution, transition, and error types.

use std::fmt;

use parangsae_core::{
    BarInterval, DecisionTime, MarketRegime, SignalId, TradFiSession, UtcMicros, VetoReason,
    BPS_SCALE, SIGNAL_SCORE_SCALE,
};

use crate::config::{ALPHA_FAMILY_COUNT, MAX_SUBCLUSTERS_PER_FAMILY};
use crate::key::DecisionKey;

/// Typed reason a [`StrategyDecision`] emitted flat (`target_ticks == 0`).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum DecisionFlatReason {
    RuleVeto(VetoReason),
    SessionClosed,
    RegimeStandDown,
    RuleDampenedToZero,
    InsufficientFamilies,
    ZeroSignal,
    SignalConflict { agreement_bps: u16 },
    HoldDeadband,
    ExitHysteresis,
}

/// Schmitt-trigger transition classification for one aggregation step.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum TransitionKind {
    HoldDeadband,
    Enter,
    Flip,
    ExitHysteresis,
    Resize,
    HoldHysteresis,
    ForcedFlat,
}

/// Full per-family and per-gate attribution for one [`StrategyDecision`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct DecisionAttribution {
    /// Per-family Stage-1 deduplicated score (`None` when the family abstained).
    pub family_scores: [Option<i64>; ALPHA_FAMILY_COUNT],
    pub family_active_counts: [u16; ALPHA_FAMILY_COUNT],
    pub total_active_votes: u16,
    pub total_abstain_votes: u16,
    /// Number of alpha families with at least one active vote (`0..=7`).
    pub active_family_count: u8,
    /// Number of active alpha families with non-zero regime weight (`0..=7`).
    pub active_weighted_families: u8,
    pub agreement_bps: u16,
    pub dampen_bps: u16,
    pub vol_scale_bps: u16,
    pub veto_signal_ids: Vec<SignalId>,
    pub veto_reasons: Vec<VetoReason>,
    /// Stage-3 pre-damping weighted score `R_raw = N * 10_000 / W`.
    pub raw_target_ticks: i64,
    /// Stage-3 damped, rule-scaled, vol-scaled candidate before Schmitt deadband.
    pub candidate_target_ticks: i64,
    /// Stage-4 final emitted target ticks after Schmitt deadband and permission caps.
    pub final_target_ticks: i64,
    pub transition: TransitionKind,
    pub flat_reason: Option<DecisionFlatReason>,
}

/// Final fixed-point strategy target produced from a [`parangsae_core::SignalBundle`]
/// and [`parangsae_core::RegimeVerdict`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct StrategyDecision {
    decision_key: [u8; 32],
    decision_ts: DecisionTime,
    bar_close_time: UtcMicros,
    interval: BarInterval,
    session: TradFiSession,
    regime: MarketRegime,
    target_ticks: i64,
    accept: bool,
    attribution: DecisionAttribution,
}

impl StrategyDecision {
    #[allow(clippy::too_many_arguments)]
    pub fn new(
        decision_key: [u8; 32],
        decision_ts: DecisionTime,
        bar_close_time: UtcMicros,
        interval: BarInterval,
        session: TradFiSession,
        regime: MarketRegime,
        target_ticks: i64,
        accept: bool,
        attribution: DecisionAttribution,
    ) -> Result<Self, StrategyError> {
        if !(-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&target_ticks) {
            return Err(StrategyError::TargetOutOfRange(target_ticks));
        }
        if attribution.final_target_ticks != target_ticks {
            return Err(StrategyError::AttributionTargetMismatch {
                target_ticks,
                final_target_ticks: attribution.final_target_ticks,
            });
        }
        if !attribution.veto_reasons.is_empty() && target_ticks != 0 {
            return Err(StrategyError::VetoedDecisionNonZeroTarget(target_ticks));
        }
        if regime == MarketRegime::SessionClosed && target_ticks != 0 {
            return Err(StrategyError::VetoedDecisionNonZeroTarget(target_ticks));
        }
        Ok(Self {
            decision_key,
            decision_ts,
            bar_close_time,
            interval,
            session,
            regime,
            target_ticks,
            accept,
            attribution,
        })
    }

    pub const fn decision_key(&self) -> [u8; 32] {
        self.decision_key
    }

    pub const fn decision_key_typed(&self) -> DecisionKey {
        DecisionKey::from_bytes(self.decision_key)
    }

    pub const fn decision_ts(&self) -> DecisionTime {
        self.decision_ts
    }

    pub const fn bar_close_time(&self) -> UtcMicros {
        self.bar_close_time
    }

    pub const fn interval(&self) -> BarInterval {
        self.interval
    }

    pub const fn session(&self) -> TradFiSession {
        self.session
    }

    pub const fn regime(&self) -> MarketRegime {
        self.regime
    }

    pub const fn target_ticks(&self) -> i64 {
        self.target_ticks
    }

    pub const fn accept(&self) -> bool {
        self.accept
    }

    pub const fn is_flat(&self) -> bool {
        self.target_ticks == 0
    }

    pub const fn flat_reason(&self) -> Option<DecisionFlatReason> {
        self.attribution.flat_reason
    }

    pub const fn attribution(&self) -> &DecisionAttribution {
        &self.attribution
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum StrategyError {
    DeadbandOutOfRange(i64),
    ExitHysteresisOutOfRange {
        exit_hysteresis_ticks: i64,
        entry_deadband_ticks: i64,
    },
    RebalanceDeltaOutOfRange(i64),
    ConflictFloorOutOfRange(u16),
    InvalidMinActiveFamilies(u8),
    FamilyCapOutOfRange(i64),
    MaxTargetOutOfRange(i64),
    TargetOutOfRange(i64),
    PrevTargetOutOfRange(i64),
    AttributionTargetMismatch {
        target_ticks: i64,
        final_target_ticks: i64,
    },
    SubclusterOutOfRange {
        id: SignalId,
        cluster_id: u8,
    },
    DecisionTimestampMismatch {
        bundle_ts: DecisionTime,
        regime_ts: DecisionTime,
    },
    VetoedDecisionNonZeroTarget(i64),
    PortfolioGrossCapOutOfRange(i64),
    PortfolioClusterCapOutOfRange {
        field: &'static str,
        bps: u16,
    },
    PortfolioNetExceedsGross {
        field: &'static str,
        net_bps: u16,
        gross_bps: u16,
    },
    DuplicatePortfolioSymbol,
    PortfolioTimestampMismatch {
        expected: DecisionTime,
        found: DecisionTime,
    },
    ArithmeticOverflow,
}

impl fmt::Display for StrategyError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::DeadbandOutOfRange(ticks) => {
                write!(
                    f,
                    "entry deadband {ticks} is outside 0..={SIGNAL_SCORE_SCALE}"
                )
            }
            Self::ExitHysteresisOutOfRange {
                exit_hysteresis_ticks,
                entry_deadband_ticks,
            } => write!(
                f,
                "exit hysteresis {exit_hysteresis_ticks} is outside 0..={entry_deadband_ticks}"
            ),
            Self::RebalanceDeltaOutOfRange(ticks) => write!(
                f,
                "rebalance delta {ticks} is outside 0..={SIGNAL_SCORE_SCALE}"
            ),
            Self::ConflictFloorOutOfRange(bps) => {
                write!(f, "conflict floor {bps} exceeds {BPS_SCALE} bps")
            }
            Self::InvalidMinActiveFamilies(n) => write!(
                f,
                "min_active_families {n} must be in 1..={ALPHA_FAMILY_COUNT}"
            ),
            Self::FamilyCapOutOfRange(ticks) => {
                write!(f, "family cap {ticks} is outside 1..={SIGNAL_SCORE_SCALE}")
            }
            Self::MaxTargetOutOfRange(ticks) => {
                write!(f, "max target {ticks} is outside 1..={SIGNAL_SCORE_SCALE}")
            }
            Self::TargetOutOfRange(ticks) => write!(
                f,
                "target_ticks {ticks} is outside [-{SIGNAL_SCORE_SCALE}, {SIGNAL_SCORE_SCALE}]"
            ),
            Self::PrevTargetOutOfRange(ticks) => write!(
                f,
                "prev_target_ticks {ticks} is outside [-{SIGNAL_SCORE_SCALE}, {SIGNAL_SCORE_SCALE}]"
            ),
            Self::AttributionTargetMismatch {
                target_ticks,
                final_target_ticks,
            } => write!(
                f,
                "decision target_ticks {target_ticks} disagrees with attribution final_target_ticks {final_target_ticks}"
            ),
            Self::SubclusterOutOfRange { id, cluster_id } => write!(
                f,
                "signal {id} cluster_id {cluster_id} exceeds max {}",
                MAX_SUBCLUSTERS_PER_FAMILY - 1
            ),
            Self::DecisionTimestampMismatch {
                bundle_ts,
                regime_ts,
            } => write!(
                f,
                "signal bundle decision_ts {} does not match regime decision_ts {}",
                bundle_ts.micros(),
                regime_ts.micros()
            ),
            Self::VetoedDecisionNonZeroTarget(ticks) => {
                write!(
                    f,
                    "vetoed strategy decision cannot carry non-zero target {ticks}"
                )
            }
            Self::PortfolioGrossCapOutOfRange(ticks) => {
                write!(
                    f,
                    "portfolio max_gross_ticks {ticks} is outside 1..={SIGNAL_SCORE_SCALE}"
                )
            }
            Self::PortfolioClusterCapOutOfRange { field, bps } => {
                write!(f, "portfolio cap {field} value {bps} exceeds {BPS_SCALE} bps")
            }
            Self::PortfolioNetExceedsGross {
                field,
                net_bps,
                gross_bps,
            } => write!(
                f,
                "portfolio net cap {field} ({net_bps} bps) exceeds gross cap ({gross_bps} bps)"
            ),
            Self::DuplicatePortfolioSymbol => {
                write!(f, "duplicate symbol in portfolio allocation input")
            }
            Self::PortfolioTimestampMismatch { expected, found } => write!(
                f,
                "portfolio decision timestamp {} does not match expected {}",
                found.micros(),
                expected.micros()
            ),
            Self::ArithmeticOverflow => write!(f, "fixed-point aggregation overflow"),
        }
    }
}

impl std::error::Error for StrategyError {}
