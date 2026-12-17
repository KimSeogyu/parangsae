//! Pure fixed-point contract types shared across `parangsae-signals`,
//! `parangsae-regime`, and `parangsae-strategies`.
//!
//! Keeping these value types in `parangsae-core` guarantees zero floating-point
//! tokens across crate boundaries and zero circular workspace dependencies.

use std::fmt;

use crate::bar::BarInterval;
use crate::causal::DecisionTime;
use crate::time::UtcMicros;
use crate::tradfi_session::{FundingCadence, TradFiSession};

/// Fixed-point 1.0 directional signal score (`10^8` ticks, matching [`crate::SCALE`]).
pub const SIGNAL_SCORE_SCALE: i64 = 100_000_000;

/// Basis-point denominator (`10_000` = 100%).
pub const BPS_SCALE: u16 = 10_000;

/// Number of directional alpha generators (`SignalId(0)..=SignalId(183)`).
pub const ALPHA_SIGNAL_COUNT: usize = 184;

/// Number of non-voting rule filter generators (`SignalId(184)..=SignalId(199)`).
pub const RULE_SIGNAL_COUNT: usize = 16;

/// Total catalog size (`184 + 16 = 200`).
pub const TOTAL_SIGNAL_COUNT: usize = ALPHA_SIGNAL_COUNT + RULE_SIGNAL_COUNT;

/// Branded identifier for one signal or rule generator (`SignalId(0)..SignalId(199)`).
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct SignalId(u16);

impl SignalId {
    pub const fn new(raw: u16) -> Self {
        Self(raw)
    }

    pub const fn raw(self) -> u16 {
        self.0
    }
}

impl fmt::Display for SignalId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "S{:03}", self.0)
    }
}

/// Seven orthogonal alpha signal families (`0..=6`) plus deterministic rule filters (`7`).
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum SignalFamily {
    RthTrendMomentum,
    VolatilityRegime,
    CrossAssetRelative,
    FundingBasisCarry,
    TradFiSessionMicro,
    VolumeFlowEvent,
    RegimeMeanReversion,
    RuleFilter,
}

impl SignalFamily {
    /// The seven orthogonal alpha families in canonical index order `0..7`.
    pub const ALPHA_FAMILIES: [Self; 7] = [
        Self::RthTrendMomentum,
        Self::VolatilityRegime,
        Self::CrossAssetRelative,
        Self::FundingBasisCarry,
        Self::TradFiSessionMicro,
        Self::VolumeFlowEvent,
        Self::RegimeMeanReversion,
    ];

    /// All eight signal families including [`Self::RuleFilter`].
    pub const ALL_FAMILIES: [Self; 8] = [
        Self::RthTrendMomentum,
        Self::VolatilityRegime,
        Self::CrossAssetRelative,
        Self::FundingBasisCarry,
        Self::TradFiSessionMicro,
        Self::VolumeFlowEvent,
        Self::RegimeMeanReversion,
        Self::RuleFilter,
    ];

    pub const fn is_alpha(self) -> bool {
        !matches!(self, Self::RuleFilter)
    }

    pub const fn is_rule(self) -> bool {
        matches!(self, Self::RuleFilter)
    }

    /// Canonical dense index: `0..7` for alpha families, `7` for [`Self::RuleFilter`].
    pub const fn index(self) -> usize {
        match self {
            Self::RthTrendMomentum => 0,
            Self::VolatilityRegime => 1,
            Self::CrossAssetRelative => 2,
            Self::FundingBasisCarry => 3,
            Self::TradFiSessionMicro => 4,
            Self::VolumeFlowEvent => 5,
            Self::RegimeMeanReversion => 6,
            Self::RuleFilter => 7,
        }
    }

    /// Dense alpha index `Some(0..7)` for alpha families, `None` for [`Self::RuleFilter`].
    pub const fn alpha_index(self) -> Option<usize> {
        match self {
            Self::RuleFilter => None,
            other => Some(other.index()),
        }
    }
}

impl fmt::Display for SignalFamily {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::RthTrendMomentum => write!(f, "rth_trend_momentum"),
            Self::VolatilityRegime => write!(f, "volatility_regime"),
            Self::CrossAssetRelative => write!(f, "cross_asset_relative"),
            Self::FundingBasisCarry => write!(f, "funding_basis_carry"),
            Self::TradFiSessionMicro => write!(f, "tradfi_session_micro"),
            Self::VolumeFlowEvent => write!(f, "volume_flow_event"),
            Self::RegimeMeanReversion => write!(f, "regime_mean_reversion"),
            Self::RuleFilter => write!(f, "rule_filter"),
        }
    }
}

/// Typed reason an alpha generator abstained instead of casting a directional vote.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum AbstainReason {
    Warmup,
    RegimeMismatch,
    SessionClosed,
    NoFundingFeed,
    NoOrderFlowFeed,
    NoSpotPair,
    InsufficientActiveFunding,
    SpecialDividendMasked,
    ZeroVolumeBar,
    NotApplicableAssetClass,
    InsufficientBreadth,
    InvalidFeature,
}

impl fmt::Display for AbstainReason {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Warmup => write!(f, "warmup"),
            Self::RegimeMismatch => write!(f, "regime_mismatch"),
            Self::SessionClosed => write!(f, "session_closed"),
            Self::NoFundingFeed => write!(f, "no_funding_feed"),
            Self::NoOrderFlowFeed => write!(f, "no_order_flow_feed"),
            Self::NoSpotPair => write!(f, "no_spot_pair"),
            Self::InsufficientActiveFunding => write!(f, "insufficient_active_funding"),
            Self::SpecialDividendMasked => write!(f, "special_dividend_masked"),
            Self::ZeroVolumeBar => write!(f, "zero_volume_bar"),
            Self::NotApplicableAssetClass => write!(f, "not_applicable_asset_class"),
            Self::InsufficientBreadth => write!(f, "insufficient_breadth"),
            Self::InvalidFeature => write!(f, "invalid_feature"),
        }
    }
}

/// Typed reason a deterministic rule filter dampened exposure or issued a hard veto.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum VetoReason {
    UnderlyingClosed,
    ExtendedHoursDampen,
    PreReopenAuction,
    GapShock,
    ExtremeVolatility,
    VolOfVolStress,
    DispersionShock,
    SpecialDividendWindow,
    IlliquidBar,
    ThinLiquidity,
    BasisDislocation,
    MarkLastDivergence,
    StaleFeed,
    CryptoProxyCap,
    ExcludedInstrument,
}

impl fmt::Display for VetoReason {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::UnderlyingClosed => write!(f, "underlying_closed"),
            Self::ExtendedHoursDampen => write!(f, "extended_hours_dampen"),
            Self::PreReopenAuction => write!(f, "pre_reopen_auction"),
            Self::GapShock => write!(f, "gap_shock"),
            Self::ExtremeVolatility => write!(f, "extreme_volatility"),
            Self::VolOfVolStress => write!(f, "vol_of_vol_stress"),
            Self::DispersionShock => write!(f, "dispersion_shock"),
            Self::SpecialDividendWindow => write!(f, "special_dividend_window"),
            Self::IlliquidBar => write!(f, "illiquid_bar"),
            Self::ThinLiquidity => write!(f, "thin_liquidity"),
            Self::BasisDislocation => write!(f, "basis_dislocation"),
            Self::MarkLastDivergence => write!(f, "mark_last_divergence"),
            Self::StaleFeed => write!(f, "stale_feed"),
            Self::CryptoProxyCap => write!(f, "crypto_proxy_cap"),
            Self::ExcludedInstrument => write!(f, "excluded_instrument"),
        }
    }
}

/// Directional fixed-point vote in `[-SIGNAL_SCORE_SCALE, SIGNAL_SCORE_SCALE]` or abstention.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum VoteValue {
    Vote(i64),
    Abstain(AbstainReason),
}

/// Pure fixed-point vote from a single alpha signal generator (`SignalFamily` `0..=6`).
///
/// `cluster_id` identifies the intra-family economic sub-cluster (e.g. `0` = `0A`, `1` = `0B`)
/// used by Stage 1 intra-family deduplication so lookback density cannot hijack family weight.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct AlphaVote {
    id: SignalId,
    family: SignalFamily,
    cluster_id: u8,
    value: VoteValue,
}

impl AlphaVote {
    /// Construct an active directional vote after validating family and score bounds.
    pub fn vote(
        id: SignalId,
        family: SignalFamily,
        cluster_id: u8,
        score_ticks: i64,
    ) -> Result<Self, SignalContractError> {
        if !family.is_alpha() {
            return Err(SignalContractError::AlphaFamilyRequired { id });
        }
        if !(-SIGNAL_SCORE_SCALE..=SIGNAL_SCORE_SCALE).contains(&score_ticks) {
            return Err(SignalContractError::ScoreOutOfRange { id, score_ticks });
        }
        Ok(Self {
            id,
            family,
            cluster_id,
            value: VoteValue::Vote(score_ticks),
        })
    }

    /// Construct an explicit abstention for an alpha generator.
    pub fn abstain(
        id: SignalId,
        family: SignalFamily,
        cluster_id: u8,
        reason: AbstainReason,
    ) -> Result<Self, SignalContractError> {
        if !family.is_alpha() {
            return Err(SignalContractError::AlphaFamilyRequired { id });
        }
        Ok(Self {
            id,
            family,
            cluster_id,
            value: VoteValue::Abstain(reason),
        })
    }

    pub const fn id(self) -> SignalId {
        self.id
    }

    pub const fn family(self) -> SignalFamily {
        self.family
    }

    pub const fn cluster_id(self) -> u8 {
        self.cluster_id
    }

    pub const fn value(self) -> VoteValue {
        self.value
    }

    pub const fn is_active(self) -> bool {
        matches!(self.value, VoteValue::Vote(_))
    }

    pub const fn active_score_ticks(self) -> Option<i64> {
        match self.value {
            VoteValue::Vote(score_ticks) => Some(score_ticks),
            VoteValue::Abstain(_) => None,
        }
    }

    pub const fn abstain_reason(self) -> Option<AbstainReason> {
        match self.value {
            VoteValue::Vote(_) => None,
            VoteValue::Abstain(reason) => Some(reason),
        }
    }
}

/// Non-voting safety interlock action emitted by a Family 7 `RuleFilter` generator.
///
/// There is intentionally no conversion from [`RuleAction`] to [`AlphaVote`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum RuleAction {
    Pass,
    Dampen { scale_bps: u16, reason: VetoReason },
    Veto(VetoReason),
}

/// Pure fixed-point output from one deterministic rule generator (`SignalId(184)..=SignalId(199)`).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct RuleOutput {
    id: SignalId,
    action: RuleAction,
}

impl RuleOutput {
    pub const fn pass(id: SignalId) -> Self {
        Self {
            id,
            action: RuleAction::Pass,
        }
    }

    pub fn dampen(
        id: SignalId,
        scale_bps: u16,
        reason: VetoReason,
    ) -> Result<Self, SignalContractError> {
        if scale_bps > BPS_SCALE {
            return Err(SignalContractError::BpsOutOfRange {
                field: "scale_bps",
                bps: scale_bps,
            });
        }
        Ok(Self {
            id,
            action: RuleAction::Dampen { scale_bps, reason },
        })
    }

    pub const fn veto(id: SignalId, reason: VetoReason) -> Self {
        Self {
            id,
            action: RuleAction::Veto(reason),
        }
    }

    pub const fn id(self) -> SignalId {
        self.id
    }

    pub const fn action(self) -> RuleAction {
        self.action
    }

    pub const fn is_veto(self) -> bool {
        matches!(self.action, RuleAction::Veto(_))
    }

    pub const fn scale_bps(self) -> u16 {
        match self.action {
            RuleAction::Pass => BPS_SCALE,
            RuleAction::Dampen { scale_bps, .. } => scale_bps,
            RuleAction::Veto(_) => 0,
        }
    }
}

/// Unsigned/fixed-point regime diagnostics quantized from `FeatureSlab` for `parangsae-regime`.
///
/// Contains no directional alpha votes and no floating-point types.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct RegimeMetrics {
    /// Annualized short-window Garman-Klass volatility in basis points (e.g. `2_000` = 20%).
    pub gk_vol_short_bps: u32,
    /// Annualized long-window Garman-Klass volatility in basis points.
    pub gk_vol_long_bps: u32,
    /// Kaufman Efficiency Ratio in basis points (`0..=10_000`).
    pub efficiency_ratio_bps: u16,
    /// Vol-of-vol z-score at `10^8` scale (`100_000_000` = 1.0 sigma).
    pub vov_z_scaled: i64,
    /// Active cross-sectional dispersion ratio in basis points (`10_000` = 1.0x median).
    pub dispersion_ratio_bps: u32,
    /// Absolute mark-vs-index basis in basis points.
    pub basis_abs_bps: u32,
}

impl RegimeMetrics {
    pub const fn neutral() -> Self {
        Self {
            gk_vol_short_bps: 0,
            gk_vol_long_bps: 0,
            efficiency_ratio_bps: 0,
            vov_z_scaled: 0,
            dispersion_ratio_bps: BPS_SCALE as u32,
            basis_abs_bps: 0,
        }
    }
}

/// Pure fixed-point output boundary from `parangsae-signals` to `parangsae-regime` and `parangsae-strategies`.
///
/// Votes and rule outputs are stored sorted by [`SignalId`] and guaranteed unique
/// across both collections so downstream aggregation is strictly permutation-invariant.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SignalBundle {
    decision_ts: DecisionTime,
    bar_close_time: UtcMicros,
    interval: BarInterval,
    session: TradFiSession,
    funding_cadence: FundingCadence,
    regime_metrics: RegimeMetrics,
    alpha_votes: Vec<AlphaVote>,
    rule_outputs: Vec<RuleOutput>,
}

impl SignalBundle {
    #[allow(clippy::too_many_arguments)]
    pub fn new(
        decision_ts: DecisionTime,
        bar_close_time: UtcMicros,
        interval: BarInterval,
        session: TradFiSession,
        funding_cadence: FundingCadence,
        regime_metrics: RegimeMetrics,
        mut alpha_votes: Vec<AlphaVote>,
        mut rule_outputs: Vec<RuleOutput>,
    ) -> Result<Self, SignalContractError> {
        if bar_close_time > decision_ts.micros() {
            return Err(SignalContractError::BarAfterDecision {
                bar_close_time,
                decision_ts,
            });
        }
        if regime_metrics.efficiency_ratio_bps > BPS_SCALE {
            return Err(SignalContractError::BpsOutOfRange {
                field: "efficiency_ratio_bps",
                bps: regime_metrics.efficiency_ratio_bps,
            });
        }
        if !alpha_votes.is_sorted_by_key(|vote| vote.id()) {
            alpha_votes.sort_by_key(|vote| vote.id());
        }
        for pair in alpha_votes.windows(2) {
            if pair[0].id() == pair[1].id() {
                return Err(SignalContractError::DuplicateSignalId(pair[0].id()));
            }
        }
        if !rule_outputs.is_sorted_by_key(|rule| rule.id()) {
            rule_outputs.sort_by_key(|rule| rule.id());
        }
        for pair in rule_outputs.windows(2) {
            if pair[0].id() == pair[1].id() {
                return Err(SignalContractError::DuplicateSignalId(pair[0].id()));
            }
        }
        let (mut i, mut j) = (0usize, 0usize);
        while i < alpha_votes.len() && j < rule_outputs.len() {
            let a_id = alpha_votes[i].id();
            let r_id = rule_outputs[j].id();
            if a_id == r_id {
                return Err(SignalContractError::DuplicateSignalId(a_id));
            }
            if a_id < r_id {
                i += 1;
            } else {
                j += 1;
            }
        }
        Ok(Self {
            decision_ts,
            bar_close_time,
            interval,
            session,
            funding_cadence,
            regime_metrics,
            alpha_votes,
            rule_outputs,
        })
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

    pub const fn funding_cadence(&self) -> FundingCadence {
        self.funding_cadence
    }

    pub const fn regime_metrics(&self) -> RegimeMetrics {
        self.regime_metrics
    }

    pub fn alpha_votes(&self) -> &[AlphaVote] {
        &self.alpha_votes
    }

    pub fn rule_outputs(&self) -> &[RuleOutput] {
        &self.rule_outputs
    }
}

/// High-level market regime state emitted by `parangsae-regime`.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum MarketRegime {
    TrendingLowVol,
    TrendingHighVol,
    MeanReverting,
    StressCrisis,
    SessionClosed,
}

impl MarketRegime {
    /// Pre-registered default per-family weight vector `[F0..F6]` in basis points (`0..=10_000`).
    pub const fn default_family_weights_bps(self) -> [u16; 7] {
        match self {
            Self::TrendingLowVol => [10_000, 8_000, 10_000, 8_000, 7_000, 9_000, 0],
            Self::TrendingHighVol => [8_000, 10_000, 8_000, 7_000, 5_000, 8_000, 0],
            Self::MeanReverting => [3_000, 5_000, 9_000, 10_000, 9_000, 7_000, 10_000],
            Self::StressCrisis => [0, 5_000, 4_000, 5_000, 0, 4_000, 0],
            Self::SessionClosed => [0, 0, 0, 0, 0, 0, 0],
        }
    }

    /// Pre-registered default volatility exposure scale in basis points (`0..=10_000`).
    pub const fn default_vol_scale_bps(self) -> u16 {
        match self {
            Self::TrendingLowVol => 10_000,
            Self::TrendingHighVol => 6_500,
            Self::MeanReverting => 10_000,
            Self::StressCrisis => 3_500,
            Self::SessionClosed => 0,
        }
    }
}

impl fmt::Display for MarketRegime {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::TrendingLowVol => write!(f, "trending_low_vol"),
            Self::TrendingHighVol => write!(f, "trending_high_vol"),
            Self::MeanReverting => write!(f, "mean_reverting"),
            Self::StressCrisis => write!(f, "stress_crisis"),
            Self::SessionClosed => write!(f, "session_closed"),
        }
    }
}

/// Exposure permission associated with a [`RegimeVerdict`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum RegimePermission {
    Allow,
    ReduceOnly { max_exposure_bps: u16 },
    StandDown,
}

/// Pure fixed-point regime verdict shared between `parangsae-regime` and `parangsae-strategies`.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct RegimeVerdict {
    decision_ts: DecisionTime,
    regime: MarketRegime,
    permission: RegimePermission,
    family_weights_bps: [u16; 7],
    vol_scale_bps: u16,
    confidence_bps: u16,
}

impl RegimeVerdict {
    /// Validate regime consistency:
    /// - each weight in `family_weights_bps` is `<= 10_000`
    /// - `vol_scale_bps <= 10_000` and `confidence_bps <= 10_000`
    /// - `MarketRegime::SessionClosed` requires `RegimePermission::StandDown`
    /// - `RegimePermission::StandDown` requires `vol_scale_bps == 0` and all weights `0`
    /// - `RegimePermission::ReduceOnly { max_exposure_bps }` requires `vol_scale_bps <= max_exposure_bps <= 10_000`
    pub fn new(
        decision_ts: DecisionTime,
        regime: MarketRegime,
        permission: RegimePermission,
        family_weights_bps: [u16; 7],
        vol_scale_bps: u16,
        confidence_bps: u16,
    ) -> Result<Self, SignalContractError> {
        for bps in family_weights_bps {
            if bps > BPS_SCALE {
                return Err(SignalContractError::BpsOutOfRange {
                    field: "family_weights_bps",
                    bps,
                });
            }
        }
        if vol_scale_bps > BPS_SCALE {
            return Err(SignalContractError::BpsOutOfRange {
                field: "vol_scale_bps",
                bps: vol_scale_bps,
            });
        }
        if confidence_bps > BPS_SCALE {
            return Err(SignalContractError::BpsOutOfRange {
                field: "confidence_bps",
                bps: confidence_bps,
            });
        }
        if regime == MarketRegime::SessionClosed && permission != RegimePermission::StandDown {
            return Err(SignalContractError::InvalidRegimePermission {
                regime,
                permission,
                vol_scale_bps,
            });
        }
        match permission {
            RegimePermission::Allow => {}
            RegimePermission::ReduceOnly { max_exposure_bps } => {
                if max_exposure_bps > BPS_SCALE {
                    return Err(SignalContractError::BpsOutOfRange {
                        field: "max_exposure_bps",
                        bps: max_exposure_bps,
                    });
                }
                if vol_scale_bps > max_exposure_bps {
                    return Err(SignalContractError::InvalidRegimePermission {
                        regime,
                        permission,
                        vol_scale_bps,
                    });
                }
            }
            RegimePermission::StandDown => {
                if vol_scale_bps != 0 || family_weights_bps.iter().any(|&w| w != 0) {
                    return Err(SignalContractError::InvalidRegimePermission {
                        regime,
                        permission,
                        vol_scale_bps,
                    });
                }
            }
        }
        Ok(Self {
            decision_ts,
            regime,
            permission,
            family_weights_bps,
            vol_scale_bps,
            confidence_bps,
        })
    }

    /// Construct a [`RegimeVerdict`] using [`MarketRegime::default_family_weights_bps`] and
    /// [`MarketRegime::default_vol_scale_bps`].
    pub fn with_defaults(
        decision_ts: DecisionTime,
        regime: MarketRegime,
        confidence_bps: u16,
    ) -> Result<Self, SignalContractError> {
        let permission = match regime {
            MarketRegime::SessionClosed => RegimePermission::StandDown,
            MarketRegime::StressCrisis => RegimePermission::ReduceOnly {
                max_exposure_bps: regime.default_vol_scale_bps(),
            },
            MarketRegime::TrendingLowVol
            | MarketRegime::TrendingHighVol
            | MarketRegime::MeanReverting => RegimePermission::Allow,
        };
        Self::new(
            decision_ts,
            regime,
            permission,
            regime.default_family_weights_bps(),
            regime.default_vol_scale_bps(),
            confidence_bps,
        )
    }

    pub const fn decision_ts(self) -> DecisionTime {
        self.decision_ts
    }

    pub const fn regime(self) -> MarketRegime {
        self.regime
    }

    pub const fn permission(self) -> RegimePermission {
        self.permission
    }

    pub const fn family_weights_bps(self) -> [u16; 7] {
        self.family_weights_bps
    }

    pub const fn vol_scale_bps(self) -> u16 {
        self.vol_scale_bps
    }

    pub const fn confidence_bps(self) -> u16 {
        self.confidence_bps
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum SignalContractError {
    AlphaFamilyRequired {
        id: SignalId,
    },
    ScoreOutOfRange {
        id: SignalId,
        score_ticks: i64,
    },
    BpsOutOfRange {
        field: &'static str,
        bps: u16,
    },
    DuplicateSignalId(SignalId),
    BarAfterDecision {
        bar_close_time: UtcMicros,
        decision_ts: DecisionTime,
    },
    InvalidRegimePermission {
        regime: MarketRegime,
        permission: RegimePermission,
        vol_scale_bps: u16,
    },
}

impl fmt::Display for SignalContractError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::AlphaFamilyRequired { id } => {
                write!(f, "alpha vote {id} cannot use SignalFamily::RuleFilter")
            }
            Self::ScoreOutOfRange { id, score_ticks } => write!(
                f,
                "alpha vote {id} score {score_ticks} is outside [-{SIGNAL_SCORE_SCALE}, {SIGNAL_SCORE_SCALE}]"
            ),
            Self::BpsOutOfRange { field, bps } => {
                write!(f, "{field} value {bps} exceeds {BPS_SCALE} bps")
            }
            Self::DuplicateSignalId(id) => write!(f, "duplicate signal id {id} in SignalBundle"),
            Self::BarAfterDecision {
                bar_close_time,
                decision_ts,
            } => write!(
                f,
                "bar close time {bar_close_time} is after decision time {}",
                decision_ts.micros()
            ),
            Self::InvalidRegimePermission {
                regime,
                permission,
                vol_scale_bps,
            } => write!(
                f,
                "invalid regime permission {permission:?} with vol_scale_bps={vol_scale_bps} for {regime}"
            ),
        }
    }
}

impl std::error::Error for SignalContractError {}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn alpha_vote_rejects_rule_family_and_out_of_range_values() {
        let id = SignalId::new(0);
        assert_eq!(
            AlphaVote::vote(id, SignalFamily::RuleFilter, 0, 0),
            Err(SignalContractError::AlphaFamilyRequired { id })
        );
        assert_eq!(
            AlphaVote::abstain(id, SignalFamily::RuleFilter, 0, AbstainReason::Warmup),
            Err(SignalContractError::AlphaFamilyRequired { id })
        );
        assert_eq!(
            AlphaVote::vote(
                id,
                SignalFamily::RthTrendMomentum,
                0,
                SIGNAL_SCORE_SCALE + 1
            ),
            Err(SignalContractError::ScoreOutOfRange {
                id,
                score_ticks: SIGNAL_SCORE_SCALE + 1
            })
        );
        assert_eq!(
            RuleOutput::dampen(
                SignalId::new(185),
                BPS_SCALE + 1,
                VetoReason::ExtendedHoursDampen
            ),
            Err(SignalContractError::BpsOutOfRange {
                field: "scale_bps",
                bps: BPS_SCALE + 1
            })
        );
    }

    #[test]
    fn signal_bundle_sorts_canonically_and_rejects_duplicates_and_future_bars() {
        let d = DecisionTime::from_micros(UtcMicros::from_micros(60_000_000));
        let close = UtcMicros::from_micros(59_999_000);
        let v2 =
            AlphaVote::vote(SignalId::new(54), SignalFamily::CrossAssetRelative, 0, 10).unwrap();
        let v1 = AlphaVote::abstain(
            SignalId::new(0),
            SignalFamily::RthTrendMomentum,
            0,
            AbstainReason::Warmup,
        )
        .unwrap();
        let r184 = RuleOutput::veto(SignalId::new(184), VetoReason::UnderlyingClosed);

        let bundle = SignalBundle::new(
            d,
            close,
            BarInterval::M1,
            TradFiSession::UnderlyingClosed,
            FundingCadence::Hours8,
            RegimeMetrics::neutral(),
            vec![v2, v1],
            vec![r184],
        )
        .unwrap();
        assert_eq!(bundle.alpha_votes()[0].id(), SignalId::new(0));
        assert_eq!(bundle.alpha_votes()[1].id(), SignalId::new(54));

        // Duplicate between alpha and rule is refused.
        let r0_dup = RuleOutput::pass(SignalId::new(0));
        assert_eq!(
            SignalBundle::new(
                d,
                close,
                BarInterval::M1,
                TradFiSession::RthLiquid,
                FundingCadence::Hours4,
                RegimeMetrics::neutral(),
                vec![v1],
                vec![r0_dup],
            ),
            Err(SignalContractError::DuplicateSignalId(SignalId::new(0)))
        );

        // Bar closing after decision time is refused.
        let future_close = UtcMicros::from_micros(60_000_001);
        assert_eq!(
            SignalBundle::new(
                d,
                future_close,
                BarInterval::M1,
                TradFiSession::RthLiquid,
                FundingCadence::Hours8,
                RegimeMetrics::neutral(),
                vec![v1],
                vec![],
            ),
            Err(SignalContractError::BarAfterDecision {
                bar_close_time: future_close,
                decision_ts: d,
            })
        );
    }

    #[test]
    fn regime_verdict_enforces_stand_down_and_session_closed_invariants() {
        let d = DecisionTime::from_micros(UtcMicros::from_micros(60_000_000));
        assert!(matches!(
            RegimeVerdict::new(
                d,
                MarketRegime::SessionClosed,
                RegimePermission::Allow,
                MarketRegime::TrendingLowVol.default_family_weights_bps(),
                10_000,
                10_000,
            ),
            Err(SignalContractError::InvalidRegimePermission { .. })
        ));
        assert!(matches!(
            RegimeVerdict::new(
                d,
                MarketRegime::StressCrisis,
                RegimePermission::StandDown,
                [0; 7],
                1,
                9_000,
            ),
            Err(SignalContractError::InvalidRegimePermission { .. })
        ));
        assert!(matches!(
            RegimeVerdict::new(
                d,
                MarketRegime::StressCrisis,
                RegimePermission::ReduceOnly {
                    max_exposure_bps: 3_500
                },
                MarketRegime::StressCrisis.default_family_weights_bps(),
                5_000,
                9_000,
            ),
            Err(SignalContractError::InvalidRegimePermission { .. })
        ));
        let ok = RegimeVerdict::with_defaults(d, MarketRegime::SessionClosed, 10_000).unwrap();
        assert_eq!(ok.vol_scale_bps(), 0);
        assert_eq!(ok.permission(), RegimePermission::StandDown);
    }
}
