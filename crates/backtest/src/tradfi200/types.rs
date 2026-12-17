//! Core configuration, holdout fence, trace record, and summary types for `tradfi200`.
//!
//! Pure integer fixed-point (`10^8` ticks). No silent `Default` on `TradFi200Config`
//! or `Costs`.

use std::collections::BTreeMap;
use std::fmt;
use std::path::Path;

use parangsae_core::{
    BarInterval, DecisionTime, MarketRegime, Price, RegimePermission, RegimeVerdict, SignalBundle,
    SpecialDividendWindowSpan, Symbol, UtcMicros,
};
use parangsae_regime::{RegimeConfig, RegimeError};
use parangsae_risk::{AssetCluster as RiskCluster, RiskError};
use parangsae_signals::{AssetCluster as SignalCluster, InstrumentMeta, SignalError, WindowError};
use parangsae_sim::{Costs, FeeBps, SimError, SlippageBps};
use parangsae_strategies::{
    AggregationConfig, AssetCluster as StrategyCluster, DecisionFlatReason, PortfolioAllocation,
    PortfolioCapConfig, StrategyDecision, StrategyError,
};
use serde::{Deserialize, Serialize};

use crate::tradfi200::async_wal::AsyncWalError;

/// Locked TradFi Holdout start: `2026-11-01T00:00:00Z` in UTC microseconds.
pub const TRADFI_HOLDOUT_START_US: i64 = 1_793_491_200_000_000;

/// Locked legacy crypto Holdout start: `2025-10-01T00:00:00Z` in UTC microseconds.
pub const CRYPTO_HOLDOUT_START_US: i64 = 1_759_276_800_000_000;

/// Default maximum mark staleness for offline multi-year research tapes (14 days,
/// accommodating holiday/weekend gaps in daily and hourly historical series).
pub const DEFAULT_RESEARCH_MAX_MARK_AGE_US: u64 = 14 * 86_400 * 1_000_000;

/// Default maximum mark staleness for live paper polling sessions (5 minutes).
pub const DEFAULT_LIVE_PAPER_MAX_MARK_AGE_US: u64 = 300_000_000;

/// Directory name substrings that must never be opened during Dev runs.
pub const FORBIDDEN_HOLDOUT_DIRS: &[&str] = &[
    "holdout_tradfi8_2026_11",
    "holdout_ts_pm2_2026_11",
    "holdout_ts_pm2_r2_2026_12",
    "holdout_2025_2026",
];

/// Fail closed if `path` references any locked Holdout directory.
pub fn check_not_holdout_path(path: &Path) -> Result<(), TradFi200Error> {
    let text = path.to_string_lossy();
    for forbidden in FORBIDDEN_HOLDOUT_DIRS {
        if text.contains(forbidden) {
            return Err(TradFi200Error::HoldoutPathRefused(text.into_owned()));
        }
    }
    Ok(())
}

/// Fail closed if a TradFi observation timestamp touches or crosses `2026-11-01T00:00:00Z`.
pub fn enforce_tradfi_fence(ts: UtcMicros) -> Result<(), TradFi200Error> {
    if ts.micros() >= TRADFI_HOLDOUT_START_US {
        return Err(TradFi200Error::HoldoutTimestampRefused {
            ts_us: ts.micros(),
            fence_us: TRADFI_HOLDOUT_START_US,
        });
    }
    Ok(())
}

/// Fail closed if a legacy crypto observation timestamp touches or crosses `2025-10-01T00:00:00Z`.
pub fn enforce_crypto_fence(ts: UtcMicros) -> Result<(), TradFi200Error> {
    if ts.micros() >= CRYPTO_HOLDOUT_START_US {
        return Err(TradFi200Error::HoldoutTimestampRefused {
            ts_us: ts.micros(),
            fence_us: CRYPTO_HOLDOUT_START_US,
        });
    }
    Ok(())
}

/// Map `parangsae_signals::AssetCluster` to `parangsae_strategies::AssetCluster`.
///
/// `LeveragedEtf` is unconditionally vetoed to `0` by `SignalId(199)`; for reporting
/// and portfolio struct mapping it sits under `UsEquityBeta`.
pub const fn to_strategy_cluster(cluster: SignalCluster) -> StrategyCluster {
    match cluster {
        SignalCluster::UsEquityBeta | SignalCluster::LeveragedEtf => StrategyCluster::UsEquityBeta,
        SignalCluster::CryptoProxyEquity => StrategyCluster::CryptoProxy,
        SignalCluster::PreciousMetals => StrategyCluster::PreciousMetals,
        SignalCluster::Energy => StrategyCluster::Energy,
        SignalCluster::BroadIndex => StrategyCluster::BroadIndex,
    }
}

/// Map `parangsae_signals::AssetCluster` to `parangsae_risk::AssetCluster`.
pub const fn to_risk_cluster(cluster: SignalCluster) -> RiskCluster {
    match cluster {
        SignalCluster::UsEquityBeta | SignalCluster::LeveragedEtf => RiskCluster::UsEquityBeta,
        SignalCluster::CryptoProxyEquity => RiskCluster::CryptoProxy,
        SignalCluster::PreciousMetals => RiskCluster::PreciousMetals,
        SignalCluster::Energy => RiskCluster::Energy,
        SignalCluster::BroadIndex => RiskCluster::BroadIndex,
    }
}

/// Errors produced by `TradFi200Engine`, batch runner, or paper session.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum TradFi200Error {
    HoldoutPathRefused(String),
    HoldoutTimestampRefused { ts_us: i64, fence_us: i64 },
    InvalidConfig(&'static str),
    UnknownSymbol(String),
    DuplicateSymbol(String),
    Signal(SignalError),
    Window(WindowError),
    Regime(RegimeError),
    Strategy(StrategyError),
    Risk(RiskError),
    Sim(SimError),
    Wal(AsyncWalError),
    Io(String),
    ArithmeticOverflow,
}

impl fmt::Display for TradFi200Error {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::HoldoutPathRefused(p) => write!(f, "holdout path refused: {p}"),
            Self::HoldoutTimestampRefused { ts_us, fence_us } => {
                write!(f, "holdout timestamp refused: {ts_us} >= {fence_us}")
            }
            Self::InvalidConfig(msg) => write!(f, "invalid tradfi200 config: {msg}"),
            Self::UnknownSymbol(s) => write!(f, "unknown symbol: {s}"),
            Self::DuplicateSymbol(s) => write!(f, "duplicate symbol: {s}"),
            Self::Signal(e) => write!(f, "signal error: {e}"),
            Self::Window(e) => write!(f, "window error: {e}"),
            Self::Regime(e) => write!(f, "regime error: {e}"),
            Self::Strategy(e) => write!(f, "strategy error: {e}"),
            Self::Risk(e) => write!(f, "risk error: {e}"),
            Self::Sim(e) => write!(f, "sim error: {e}"),
            Self::Wal(e) => write!(f, "wal error: {e}"),
            Self::Io(msg) => write!(f, "io error: {msg}"),
            Self::ArithmeticOverflow => write!(f, "fixed-point arithmetic overflow"),
        }
    }
}

impl std::error::Error for TradFi200Error {}

impl From<SignalError> for TradFi200Error {
    fn from(value: SignalError) -> Self {
        Self::Signal(value)
    }
}

impl From<WindowError> for TradFi200Error {
    fn from(value: WindowError) -> Self {
        Self::Window(value)
    }
}

impl From<RegimeError> for TradFi200Error {
    fn from(value: RegimeError) -> Self {
        Self::Regime(value)
    }
}

impl From<StrategyError> for TradFi200Error {
    fn from(value: StrategyError) -> Self {
        Self::Strategy(value)
    }
}

impl From<RiskError> for TradFi200Error {
    fn from(value: RiskError) -> Self {
        Self::Risk(value)
    }
}

impl From<SimError> for TradFi200Error {
    fn from(value: SimError) -> Self {
        Self::Sim(value)
    }
}

impl From<AsyncWalError> for TradFi200Error {
    fn from(value: AsyncWalError) -> Self {
        Self::Wal(value)
    }
}

/// Static symbol specification bound into [`crate::tradfi200::TradFi200Engine`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SymbolSpec {
    pub symbol: Symbol,
    pub meta: InstrumentMeta,
    pub dividend_windows: Vec<SpecialDividendWindowSpan>,
}

impl SymbolSpec {
    pub fn new(symbol: Symbol, meta: InstrumentMeta) -> Self {
        Self {
            symbol,
            meta,
            dividend_windows: Vec::new(),
        }
    }

    pub fn with_dividend_windows(mut self, windows: Vec<SpecialDividendWindowSpan>) -> Self {
        self.dividend_windows = windows;
        self
    }

    pub const fn strategy_cluster(&self) -> StrategyCluster {
        to_strategy_cluster(self.meta.asset_cluster)
    }

    pub const fn risk_cluster(&self) -> RiskCluster {
        to_risk_cluster(self.meta.asset_cluster)
    }
}

/// Explicit, validated configuration for the 200-signal TradFi engine.
///
/// Intentionally does NOT implement `Default`: trading costs (`Costs`), deadband
/// parameters (`AggregationConfig`), regime thresholds (`RegimeConfig`), and portfolio
/// caps (`PortfolioCapConfig`) must be chosen explicitly.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct TradFi200Config {
    pub aggregation: AggregationConfig,
    pub regime: RegimeConfig,
    pub portfolio_caps: PortfolioCapConfig,
    pub costs: Costs,
    pub initial_equity_ticks: i64,
    pub primary_interval: BarInterval,
    /// Production value is `true`. Set `false` only for the RuleFilter On/Off ablation.
    pub rule_filter_enabled: bool,
    /// Production value is `true`. Set `false` only for the raw 184-vote vs 7-family ablation.
    pub conflict_deadband_enabled: bool,
    /// Extra bar delay beyond next-bar-open (`0` = standard next tradable bar open).
    pub fill_delay_bars: usize,
    /// Maximum allowed mark age in microseconds enforced by `MultiSymbolRiskGate`.
    /// Defaults to 14 days for offline research tapes; live paper sessions default to 5 minutes.
    pub max_mark_age_us: u64,
    /// When `true`, record every decision event into the TLA+ JSONL trace buffer.
    pub record_tla_trace: bool,
}

impl TradFi200Config {
    /// Headline pre-registered costs: `5 bps` taker fee + `2 bps` slippage per side.
    pub const fn headline_costs() -> Costs {
        Costs {
            taker_fee: FeeBps(5),
            slippage: SlippageBps(2),
        }
    }

    /// Stress pre-registered costs: `5 bps` taker fee + `5 bps` slippage per side.
    pub const fn stress_costs() -> Costs {
        Costs {
            taker_fee: FeeBps(5),
            slippage: SlippageBps(5),
        }
    }

    /// Primary pre-registered configuration (`entry_deadband = 0.20`, Headline `5+2 bps`).
    pub fn tradfi_primary(
        initial_equity_ticks: i64,
        primary_interval: BarInterval,
        costs: Costs,
    ) -> Result<Self, TradFi200Error> {
        Self::new(
            AggregationConfig::tradfi_primary(),
            RegimeConfig::tradfi_v1(),
            PortfolioCapConfig::tradfi_v1(),
            costs,
            initial_equity_ticks,
            primary_interval,
        )
    }

    pub fn new(
        aggregation: AggregationConfig,
        regime: RegimeConfig,
        portfolio_caps: PortfolioCapConfig,
        costs: Costs,
        initial_equity_ticks: i64,
        primary_interval: BarInterval,
    ) -> Result<Self, TradFi200Error> {
        if initial_equity_ticks <= 0 {
            return Err(TradFi200Error::InvalidConfig(
                "initial_equity_ticks must be positive",
            ));
        }
        Ok(Self {
            aggregation,
            regime,
            portfolio_caps,
            costs,
            initial_equity_ticks,
            primary_interval,
            rule_filter_enabled: true,
            conflict_deadband_enabled: true,
            fill_delay_bars: 0,
            max_mark_age_us: DEFAULT_RESEARCH_MAX_MARK_AGE_US,
            record_tla_trace: false,
        })
    }

    pub const fn with_max_mark_age_us(mut self, max_mark_age_us: u64) -> Self {
        self.max_mark_age_us = max_mark_age_us;
        self
    }

    pub const fn with_tla_trace(mut self, enabled: bool) -> Self {
        self.record_tla_trace = enabled;
        self
    }

    pub const fn with_rule_filter(mut self, enabled: bool) -> Self {
        self.rule_filter_enabled = enabled;
        self
    }

    pub const fn with_conflict_deadband(mut self, enabled: bool) -> Self {
        self.conflict_deadband_enabled = enabled;
        self
    }

    pub const fn with_fill_delay_bars(mut self, bars: usize) -> Self {
        self.fill_delay_bars = bars;
        self
    }
}

/// Raw TLA+ trace event kind consumed by `specs/tla/signals/signal-trace-check.sh`.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub enum TlaTraceEventKind {
    Commit,
    CommitHoldAck,
    CrashReplayAfterCommit,
    DuplicateReplay,
}

/// One raw JSONL line matching `specs/tla/signals/SignalAggregationTrace.tla`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct TlaTraceRecord {
    pub symbol: String,
    pub watermark_seq: u64,
    pub decision_ts: i64,
    pub bar_close_time: i64,
    pub active_families: u8,
    pub agreement_bps: u16,
    pub rule_veto: bool,
    pub regime_permission: String,
    pub target_ticks: i64,
    pub flat_reason: String,
    pub event: TlaTraceEventKind,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub committed_target: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub emit_count: Option<u64>,
}

impl TlaTraceRecord {
    pub fn from_decision(
        symbol: &Symbol,
        watermark_seq: u64,
        verdict: &RegimeVerdict,
        decision: &StrategyDecision,
        event: TlaTraceEventKind,
        committed_target: Option<&str>,
        emit_count: Option<u64>,
    ) -> Self {
        let attr = decision.attribution();
        let rule_veto = !attr.veto_reasons.is_empty();
        let regime_permission = match verdict.permission() {
            RegimePermission::Allow => "Allow",
            RegimePermission::ReduceOnly { .. } => "ReduceOnly",
            RegimePermission::StandDown => "StandDown",
        };
        let flat_reason = format_flat_reason(decision.flat_reason());
        Self {
            symbol: symbol.as_str().to_owned(),
            watermark_seq,
            decision_ts: decision.decision_ts().micros().micros(),
            bar_close_time: decision.bar_close_time().micros(),
            active_families: attr.active_weighted_families,
            agreement_bps: attr.agreement_bps,
            rule_veto,
            regime_permission: regime_permission.to_owned(),
            target_ticks: decision.target_ticks(),
            flat_reason,
            event,
            committed_target: committed_target.map(str::to_owned),
            emit_count,
        }
    }
}

pub fn target_direction_label(target_ticks: i64) -> &'static str {
    if target_ticks > 0 {
        "Long"
    } else if target_ticks < 0 {
        "Short"
    } else {
        "Flat"
    }
}

pub fn format_flat_reason(reason: Option<DecisionFlatReason>) -> String {
    match reason {
        None => "None".to_owned(),
        Some(DecisionFlatReason::RuleVeto(r)) => format!("RuleVeto({r:?})"),
        Some(DecisionFlatReason::SessionClosed) => "SessionClosed".to_owned(),
        Some(DecisionFlatReason::RegimeStandDown) => "RegimeStandDown".to_owned(),
        Some(DecisionFlatReason::RuleDampenedToZero) => "RuleDampenedToZero".to_owned(),
        Some(DecisionFlatReason::InsufficientFamilies) => "InsufficientFamilies".to_owned(),
        Some(DecisionFlatReason::ZeroSignal) => "ZeroSignal".to_owned(),
        Some(DecisionFlatReason::SignalConflict { agreement_bps }) => {
            format!("SignalConflict({agreement_bps})")
        }
        Some(DecisionFlatReason::HoldDeadband) => "HoldDeadband".to_owned(),
        Some(DecisionFlatReason::ExitHysteresis) => "ExitHysteresis".to_owned(),
    }
}

/// Complete per-symbol evaluation output for one bar step.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SymbolDecisionStep {
    pub symbol: Symbol,
    pub watermark_seq: u64,
    pub bundle: SignalBundle,
    pub verdict: RegimeVerdict,
    pub decision: StrategyDecision,
    pub duplicate_suppressed: bool,
}

/// Per-symbol next-bar-open price and trade count map passed into execution.
pub type OpenMarks = BTreeMap<Symbol, (Price, u64)>;

/// Aggregated result of executing pending next-bar-open rebalances for one step.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ExecutionBatch {
    pub trades: Vec<ExecutedTrade>,
    pub fee_ticks: i64,
    pub slippage_ticks: i64,
    pub turnover_ticks: i64,
    pub risk_approvals: usize,
    pub risk_refusals: usize,
}

/// One simulated fill executed at next tradable bar open.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct ExecutedTrade {
    pub symbol: String,
    pub fill_ts_us: i64,
    pub delta_qty_ticks: i64,
    pub fill_price_ticks: i64,
    pub notional_ticks: i64,
    pub fee_ticks: i64,
    pub slippage_ticks: i64,
    pub new_position_ticks: i64,
}

/// Observable output of one portfolio step across all active symbols.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PortfolioStepOutcome {
    pub decision_ts: DecisionTime,
    pub decisions: BTreeMap<Symbol, SymbolDecisionStep>,
    pub allocation: PortfolioAllocation,
    pub executed_trades: Vec<ExecutedTrade>,
    pub equity_ticks: i64,
    pub cash_ticks: i64,
    pub funding_pnl_ticks: i64,
    pub fee_cost_ticks: i64,
    pub slippage_cost_ticks: i64,
    pub turnover_notional_ticks: i64,
    pub risk_halted: bool,
    pub risk_approvals: usize,
    pub risk_refusals: usize,
}

/// Pure fixed-point summary metrics for a completed backtest run.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct BacktestSummary {
    pub initial_equity_ticks: i64,
    pub final_equity_ticks: i64,
    pub net_return_ticks: i64,
    pub max_drawdown_ticks: i64,
    pub sharpe_daily_ticks: Option<i64>,
    pub sharpe_ann_252_ticks: Option<i64>,
    pub sharpe_ann_365_ticks: Option<i64>,
    pub total_turnover_ticks: i128,
    pub total_fees_ticks: i64,
    pub total_slippage_ticks: i64,
    pub total_funding_ticks: i64,
    pub bars_evaluated: u64,
    pub symbol_bars_evaluated: u64,
    pub trades_executed: u64,
    pub veto_count: u64,
    pub standdown_count: u64,
    pub conflict_count: u64,
    pub deadband_hold_count: u64,
    pub abstain_total: u64,
    pub regime_counts: BTreeMap<String, u64>,
    /// Daily end-of-day `(utc_day_index, equity_ticks)` series.
    pub daily_equity_ticks: Vec<(i64, i64)>,
    /// Consecutive daily returns in `10^8` ticks.
    pub daily_return_ticks: Vec<i64>,
}

/// Compute the RTH open execution timestamp (`14:30:00 UTC` on the bar's UTC day)
/// for a UTC-midnight-aligned `BarInterval::D1` bar.
pub const fn d1_rth_open_us(bar_open_time: UtcMicros) -> UtcMicros {
    const DAY_US: i64 = 86_400_000_000;
    const RTH_OPEN_OFFSET_US: i64 = 14 * 3_600_000_000 + 30 * 60_000_000;
    let day_start = bar_open_time.micros().div_euclid(DAY_US) * DAY_US;
    UtcMicros::from_micros(day_start + RTH_OPEN_OFFSET_US)
}

/// Compute the causal decision timestamp for a UTC-midnight-aligned `BarInterval::D1` bar.
///
/// Always strictly after `bar.close_time()` (`23:59:59.999999 UTC`) and strictly before
/// the next trading day's close. For weekday-only spot/Yahoo feeds (`is_perp == false`),
/// Friday's close evaluates at Monday `14:30 UTC` (`RthLiquid`); for 24/7 perpetuals
/// (`is_perp == true`), every day evaluates at `(D + 1) 14:30 UTC` so Saturday/Sunday
/// bars naturally classify as `UnderlyingClosed`.
pub const fn d1_decision_us(bar_open_time: UtcMicros, is_perp: bool) -> UtcMicros {
    const DAY_US: i64 = 86_400_000_000;
    const RTH_OPEN_OFFSET_US: i64 = 14 * 3_600_000_000 + 30 * 60_000_000;
    let day_idx = bar_open_time.micros().div_euclid(DAY_US);
    // 1970-01-01 was Thursday (4); 0=Sun, 1=Mon, ..., 5=Fri, 6=Sat.
    let dow = (day_idx + 4).rem_euclid(7);
    let step_days = if !is_perp && dow == 5 {
        3
    } else if !is_perp && dow == 6 {
        2
    } else {
        1
    };
    UtcMicros::from_micros((day_idx + step_days) * DAY_US + RTH_OPEN_OFFSET_US)
}

pub fn market_regime_label(regime: MarketRegime) -> &'static str {
    match regime {
        MarketRegime::TrendingLowVol => "TrendingLowVol",
        MarketRegime::TrendingHighVol => "TrendingHighVol",
        MarketRegime::MeanReverting => "MeanReverting",
        MarketRegime::StressCrisis => "StressCrisis",
        MarketRegime::SessionClosed => "SessionClosed",
    }
}
