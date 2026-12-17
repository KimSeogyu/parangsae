//! Multi-symbol Binance TradFi paper risk authority with per-symbol and cluster caps.
//!
//! Enforces strict fail-closed symbol admission, causal mark checks (`Causal<'a, Price>`),
//! conservative upper-rounded notional envelopes (`upper_notional`), per-cluster
//! concentration caps (`UsEquityBeta`, `CryptoProxy`, `PreciousMetals`, `Energy`,
//! `BroadIndex`), monotonic `HaltEpoch` fencing, sticky session-loss latches, and
//! non-`Clone` [`ApprovedOrder`] issuance without any floating-point arithmetic.

#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]
#![deny(clippy::unwrap_used)]

use std::collections::{BTreeMap, BTreeSet};
use std::fmt;
use std::sync::Arc;

use parangsae_core::{Amount, Causal, DecisionTime, Price, Qty, Side, Symbol, BPS_SCALE, SCALE};

use crate::gate::{
    upper_notional, ApprovedOrder, DispatchDecision, SettlementOutcome, SpentApproval,
};
use crate::types::{
    ExposureEnvelope, ExposureState, FillKey, FillReceipt, HaltCause, HaltEpoch, Mono, OrderId,
    OrderRequest, ReconciledOrder, ReservationPhase, RiskError, Settlement, TerminalEvidence,
    TerminalStatus,
};

const BPS_I128: i128 = BPS_SCALE as i128;

/// Economic risk cluster for multi-symbol Binance TradFi exposure caps.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum AssetCluster {
    UsEquityBeta,
    CryptoProxy,
    PreciousMetals,
    Energy,
    BroadIndex,
}

impl AssetCluster {
    pub const ALL: [Self; 5] = [
        Self::UsEquityBeta,
        Self::CryptoProxy,
        Self::PreciousMetals,
        Self::Energy,
        Self::BroadIndex,
    ];
}

impl fmt::Display for AssetCluster {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::UsEquityBeta => write!(f, "us_equity_beta"),
            Self::CryptoProxy => write!(f, "crypto_proxy"),
            Self::PreciousMetals => write!(f, "precious_metals"),
            Self::Energy => write!(f, "energy"),
            Self::BroadIndex => write!(f, "broad_index"),
        }
    }
}

/// Validated pure-integer instrument risk and lot rules for one symbol.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct InstrumentRiskRule {
    symbol: Symbol,
    cluster: AssetCluster,
    tick_size_ticks: i64,
    step_size_ticks: i64,
    min_qty: Qty,
    max_qty: Qty,
    min_notional: Amount,
    max_notional: Amount,
    max_position: Qty,
}

impl InstrumentRiskRule {
    #[allow(clippy::too_many_arguments)]
    pub fn new(
        symbol: Symbol,
        cluster: AssetCluster,
        tick_size_ticks: i64,
        step_size_ticks: i64,
        min_qty: Qty,
        max_qty: Qty,
        min_notional: Amount,
        max_notional: Amount,
        max_position: Qty,
    ) -> Result<Self, RiskError> {
        if tick_size_ticks <= 0
            || step_size_ticks <= 0
            || min_qty.ticks() <= 0
            || max_qty.ticks() < min_qty.ticks()
            || min_qty.ticks() % step_size_ticks != 0
            || max_qty.ticks() % step_size_ticks != 0
            || max_notional.ticks() <= 0
            || max_notional.ticks() < min_notional.ticks()
            || max_position.ticks() <= 0
        {
            return Err(RiskError::InvalidLimits);
        }
        Ok(Self {
            symbol,
            cluster,
            tick_size_ticks,
            step_size_ticks,
            min_qty,
            max_qty,
            min_notional,
            max_notional,
            max_position,
        })
    }

    /// Construct a verified Binance TradFi instrument preset for common symbols
    /// (`XAUUSDT`, `XAGUSDT`, `CLUSDT`, `BZUSDT`, `NATGASUSDT`, `SPYUSDT`, `QQQUSDT`,
    /// `EWYUSDT`, `NVDAUSDT`, `COINUSDT`, `MSTRUSDT`, etc.).
    pub fn tradfi_preset(
        symbol_str: &str,
        max_notional: Amount,
        max_position: Qty,
    ) -> Result<Self, RiskError> {
        let symbol = Symbol::new(symbol_str).map_err(|_| RiskError::UnknownSymbol)?;
        let (cluster, tick_size, step_size, min_qty, max_qty, min_notional) = match symbol.as_str()
        {
            // Precious metals (24x5 COMEX/LBMA)
            "XAUUSDT" => (
                AssetCluster::PreciousMetals,
                1_000_000,       // 0.01
                100_000,         // 0.001
                100_000,         // 0.001
                100_000_000_000, // 1_000
                500_000_000,     // 5 USDT
            ),
            "XAGUSDT" | "XPTUSDT" | "XPDUSDT" => (
                AssetCluster::PreciousMetals,
                100_000,           // 0.001
                1_000_000,         // 0.01
                1_000_000,         // 0.01
                1_000_000_000_000, // 10_000
                500_000_000,       // 5 USDT
            ),
            // Energy commodities (24x5 NYMEX/ICE)
            "CLUSDT" | "BZUSDT" | "NATGASUSDT" => (
                AssetCluster::Energy,
                100_000,           // 0.001
                1_000_000,         // 0.01
                1_000_000,         // 0.01
                1_000_000_000_000, // 10_000
                500_000_000,       // 5 USDT
            ),
            // Broad equity index ETFs
            "SPYUSDT" | "QQQUSDT" | "EWYUSDT" | "EWJUSDT" => (
                AssetCluster::BroadIndex,
                1_000_000,         // 0.01
                1_000_000,         // 0.01
                1_000_000,         // 0.01
                1_000_000_000_000, // 10_000
                500_000_000,       // 5 USDT
            ),
            // Crypto-proxy single-stock perpetuals (subject to strict 25% CryptoProxy cap)
            "COINUSDT" | "CRCLUSDT" | "HOODUSDT" | "MSTRUSDT" => (
                AssetCluster::CryptoProxy,
                1_000_000,         // 0.01
                1_000_000,         // 0.01
                1_000_000,         // 0.01
                1_000_000_000_000, // 10_000
                500_000_000,       // 5 USDT
            ),
            // US equity beta single-stock perpetuals
            "NVDAUSDT" | "AAPLUSDT" | "MSFTUSDT" | "AMZNUSDT" | "GOOGLUSDT" | "METAUSDT"
            | "TSLAUSDT" | "AMDUSDT" | "MUUSDT" | "INTCUSDT" | "AVGOUSDT" | "ORCLUSDT"
            | "PLTRUSDT" | "SNDKUSDT" | "SPCXUSDT" | "XOMUSDT" | "XLEUSDT" => (
                AssetCluster::UsEquityBeta,
                1_000_000,         // 0.01
                1_000_000,         // 0.01
                1_000_000,         // 0.01
                1_000_000_000_000, // 10_000
                500_000_000,       // 5 USDT
            ),
            _ => return Err(RiskError::UnknownSymbol),
        };

        let min_qty = Qty::from_ticks(min_qty).map_err(|_| RiskError::InvalidLimits)?;
        let max_qty = Qty::from_ticks(max_qty).map_err(|_| RiskError::InvalidLimits)?;
        let min_notional =
            Amount::from_ticks(min_notional).map_err(|_| RiskError::InvalidLimits)?;
        Self::new(
            symbol,
            cluster,
            tick_size,
            step_size,
            min_qty,
            max_qty,
            min_notional,
            max_notional,
            max_position,
        )
    }

    pub fn symbol(&self) -> &Symbol {
        &self.symbol
    }

    pub const fn cluster(&self) -> AssetCluster {
        self.cluster
    }

    pub const fn tick_size_ticks(&self) -> i64 {
        self.tick_size_ticks
    }

    pub const fn step_size_ticks(&self) -> i64 {
        self.step_size_ticks
    }

    pub const fn min_qty(&self) -> Qty {
        self.min_qty
    }

    pub const fn max_qty(&self) -> Qty {
        self.max_qty
    }

    pub const fn min_notional(&self) -> Amount {
        self.min_notional
    }

    pub const fn max_notional(&self) -> Amount {
        self.max_notional
    }

    pub const fn max_position(&self) -> Qty {
        self.max_position
    }

    /// Validate an order's quantity step, min/max lot size, and min/max notional
    /// at the causal mark price. `reduce_only` orders bypass `min_notional` so
    /// dust closes are never trapped.
    pub fn validate_order(&self, request: &OrderRequest, mark: Price) -> Result<(), RiskError> {
        if request.symbol() != &self.symbol {
            return Err(RiskError::WrongSymbol);
        }
        if mark.ticks() == 0 {
            return Err(RiskError::InvalidInitialState);
        }
        let qty = request.qty().ticks();
        if qty < self.min_qty.ticks()
            || qty > self.max_qty.ticks()
            || qty % self.step_size_ticks != 0
        {
            return Err(RiskError::InstrumentRules);
        }
        if !request.reduce_only() {
            let notional = upper_notional(i128::from(qty), mark)?;
            if notional < i128::from(self.min_notional.ticks()) {
                return Err(RiskError::InstrumentRules);
            }
            if notional > i128::from(self.max_notional.ticks()) {
                return Err(RiskError::NotionalLimit);
            }
        }
        Ok(())
    }
}

/// Validated gross exposure cap for one [`AssetCluster`].
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct ClusterLimit {
    max_notional: Amount,
    max_share_bps: u16,
}

impl ClusterLimit {
    pub fn new(max_notional: Amount, max_share_bps: u16) -> Result<Self, RiskError> {
        if max_notional.ticks() <= 0 || max_share_bps == 0 || max_share_bps > BPS_SCALE {
            return Err(RiskError::InvalidLimits);
        }
        Ok(Self {
            max_notional,
            max_share_bps,
        })
    }

    pub const fn max_notional(self) -> Amount {
        self.max_notional
    }

    pub const fn max_share_bps(self) -> u16 {
        self.max_share_bps
    }
}

/// Validated multi-symbol risk configuration. Fail-closed: only symbols present in
/// `instruments` can ever be approved, and every referenced cluster must define a
/// [`ClusterLimit`].
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct MultiSymbolRiskConfig {
    instruments: BTreeMap<Symbol, InstrumentRiskRule>,
    cluster_limits: BTreeMap<AssetCluster, ClusterLimit>,
    max_portfolio_notional: Amount,
    max_session_loss: Amount,
    max_approval_age_us: u64,
    max_mark_age_us: u64,
    capacity: usize,
}

impl MultiSymbolRiskConfig {
    pub fn new(
        instruments: Vec<InstrumentRiskRule>,
        cluster_limits: BTreeMap<AssetCluster, ClusterLimit>,
        max_portfolio_notional: Amount,
        max_session_loss: Amount,
        max_approval_age_us: u64,
        max_mark_age_us: u64,
        capacity: usize,
    ) -> Result<Self, RiskError> {
        if instruments.is_empty()
            || max_portfolio_notional.ticks() <= 0
            || max_session_loss.ticks() <= 0
            || max_approval_age_us == 0
            || max_mark_age_us == 0
            || capacity == 0
        {
            return Err(RiskError::InvalidLimits);
        }
        let mut by_symbol = BTreeMap::new();
        for rule in instruments {
            if !cluster_limits.contains_key(&rule.cluster()) {
                return Err(RiskError::InvalidLimits);
            }
            if by_symbol.insert(rule.symbol().clone(), rule).is_some() {
                return Err(RiskError::InvalidLimits);
            }
        }
        Ok(Self {
            instruments: by_symbol,
            cluster_limits,
            max_portfolio_notional,
            max_session_loss,
            max_approval_age_us,
            max_mark_age_us,
            capacity,
        })
    }

    /// Standard Binance TradFi multi-symbol preset covering metals, energy,
    /// broad indices, US equity beta, and crypto-proxy sleeves with pre-registered
    /// cluster caps (`CryptoProxy <= 25%`, `UsEquityBeta <= 40%`,
    /// `PreciousMetals <= 40%`, `Energy <= 40%`, `BroadIndex <= 100%`).
    pub fn tradfi_default(initial_equity_ticks: i64) -> Result<Self, RiskError> {
        if initial_equity_ticks <= 0 {
            return Err(RiskError::InvalidInitialState);
        }
        let eq = i128::from(initial_equity_ticks);
        let share = |bps: i128| -> Result<Amount, RiskError> {
            let ticks = eq.checked_mul(bps).ok_or(RiskError::Overflow)? / BPS_I128;
            let ticks_i64 = i64::try_from(ticks).map_err(|_| RiskError::Overflow)?;
            Amount::from_ticks(ticks_i64.max(1)).map_err(|_| RiskError::InvalidLimits)
        };
        let per_symbol_notional = share(2_500)?; // 25% per single symbol
        let max_pos = Qty::from_ticks(1_000_000 * SCALE as i64).map_err(|_| RiskError::Overflow)?;

        let symbols = [
            "XAUUSDT",
            "XAGUSDT",
            "CLUSDT",
            "BZUSDT",
            "NATGASUSDT",
            "SPYUSDT",
            "QQQUSDT",
            "EWYUSDT",
            "NVDAUSDT",
            "AAPLUSDT",
            "MSFTUSDT",
            "AMZNUSDT",
            "GOOGLUSDT",
            "METAUSDT",
            "TSLAUSDT",
            "COINUSDT",
            "CRCLUSDT",
            "HOODUSDT",
            "MSTRUSDT",
        ];
        let mut rules = Vec::with_capacity(symbols.len());
        for sym in symbols {
            rules.push(InstrumentRiskRule::tradfi_preset(
                sym,
                per_symbol_notional,
                max_pos,
            )?);
        }
        let mut clusters = BTreeMap::new();
        clusters.insert(
            AssetCluster::CryptoProxy,
            ClusterLimit::new(share(2_500)?, 2_500)?,
        );
        clusters.insert(
            AssetCluster::UsEquityBeta,
            ClusterLimit::new(share(4_000)?, 4_000)?,
        );
        clusters.insert(
            AssetCluster::PreciousMetals,
            ClusterLimit::new(share(4_000)?, 4_000)?,
        );
        clusters.insert(
            AssetCluster::Energy,
            ClusterLimit::new(share(4_000)?, 4_000)?,
        );
        clusters.insert(
            AssetCluster::BroadIndex,
            ClusterLimit::new(share(10_000)?, 10_000)?,
        );
        Self::new(
            rules,
            clusters,
            share(10_000)?,
            share(600)?, // 6% sticky session drawdown halt
            5_000_000,   // 5s max approval age
            60_000_000,  // 60s max mark age
            256,
        )
    }

    pub fn instrument(&self, symbol: &Symbol) -> Option<&InstrumentRiskRule> {
        self.instruments.get(symbol)
    }

    pub fn instruments(&self) -> &BTreeMap<Symbol, InstrumentRiskRule> {
        &self.instruments
    }

    pub fn cluster_limit(&self, cluster: AssetCluster) -> Option<ClusterLimit> {
        self.cluster_limits.get(&cluster).copied()
    }

    pub const fn max_portfolio_notional(&self) -> Amount {
        self.max_portfolio_notional
    }

    pub const fn max_session_loss(&self) -> Amount {
        self.max_session_loss
    }

    pub const fn max_approval_age_us(&self) -> u64 {
        self.max_approval_age_us
    }

    pub const fn max_mark_age_us(&self) -> u64 {
        self.max_mark_age_us
    }

    pub const fn capacity(&self) -> usize {
        self.capacity
    }
}

/// Causal valuation and accounting context supplied by the owning multi-symbol engine.
#[derive(Debug)]
pub struct MultiSymbolRiskContext<'a> {
    pub now: Mono,
    pub decision: DecisionTime,
    pub marks: BTreeMap<Symbol, Causal<'a, Price>>,
    pub positions: BTreeMap<Symbol, i64>,
    pub equity_ticks: i64,
}

/// Complete multi-symbol paper reconciliation cut.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct MultiSymbolReconciliation {
    pub positions: BTreeMap<Symbol, i64>,
    pub orders: Vec<ReconciledOrder>,
}

/// Read-only snapshot of [`MultiSymbolRiskGate`] state.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct MultiSymbolSnapshot {
    pub positions: BTreeMap<Symbol, i64>,
    pub epoch: HaltEpoch,
    pub halted: bool,
    pub loss_latched: bool,
    pub exposure: ExposureState,
    pub version: u64,
    pub orders: Vec<ReconciledOrder>,
}

/// Complete durable state of [`MultiSymbolRiskGate`] for crash/restart recovery.
///
/// Captures positions, equity, sticky halt/loss latches, monotonic `HaltEpoch`,
/// `ExposureState`, clocks, version, and ticket counters without exposing internal
/// issuer tokens or requiring serialization dependencies in `parangsae-risk`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct MultiSymbolGateState {
    pub initial_equity: i64,
    pub positions: BTreeMap<Symbol, i64>,
    pub equity: i64,
    pub epoch: u64,
    pub halted: bool,
    pub loss_latched: bool,
    pub bound_violation: bool,
    pub exhausted: bool,
    pub exposure: ExposureState,
    pub last_now: Mono,
    pub last_decision: Option<parangsae_core::UtcMicros>,
    pub version: u64,
    pub next_ticket: u64,
    pub reconciled_version: Option<u64>,
}

#[derive(Clone, Debug)]
struct MultiReservation {
    request: OrderRequest,
    remaining: Qty,
    cumulative: Qty,
    phase: ReservationPhase,
    ticket: u64,
    terminal: Option<TerminalEvidence>,
    terminal_seq: Option<u64>,
}

#[derive(Clone, Debug)]
struct MultiRiskState {
    positions: BTreeMap<Symbol, i64>,
    equity: i64,
    epoch: HaltEpoch,
    halted: bool,
    loss_latched: bool,
    bound_violation: bool,
    exhausted: bool,
    exposure: ExposureState,
    last_now: Mono,
    last_decision: Option<parangsae_core::UtcMicros>,
    version: u64,
    next_ticket: u64,
    reconciled_version: Option<u64>,
    orders: BTreeMap<OrderId, MultiReservation>,
    active_orders: BTreeSet<OrderId>,
    intent_orders: BTreeMap<u128, BTreeSet<OrderId>>,
    next_terminal_seq: u64,
    terminal_queue: BTreeMap<u64, OrderId>,
    fills: BTreeMap<FillKey, FillReceipt>,
}

/// Staged dispatch decision for [`MultiSymbolRiskGate`]. Dropping without `commit()`
/// leaves the gate unchanged.
#[must_use]
pub struct MultiPreparedDispatch<'a> {
    gate: &'a mut MultiSymbolRiskGate,
    next: MultiRiskState,
    decision: DispatchDecision,
}

impl MultiPreparedDispatch<'_> {
    pub fn decision(&self) -> &DispatchDecision {
        &self.decision
    }
    pub fn commit(self) -> DispatchDecision {
        self.gate.state = self.next;
        self.decision
    }
}

/// Staged settlement batch for [`MultiSymbolRiskGate`]. Dropping without `commit()`
/// changes no positions, receipts, or reservations.
#[must_use]
pub struct MultiPreparedSettlement<'a> {
    gate: &'a mut MultiSymbolRiskGate,
    next: MultiRiskState,
    outcomes: Vec<SettlementOutcome>,
}

impl MultiPreparedSettlement<'_> {
    pub fn outcomes(&self) -> &[SettlementOutcome] {
        &self.outcomes
    }
    pub fn position_ticks(&self, symbol: &Symbol) -> i64 {
        self.next.positions.get(symbol).copied().unwrap_or(0)
    }
    pub fn commit(self) -> Vec<SettlementOutcome> {
        self.gate.state = self.next;
        self.outcomes
    }
}

/// Multi-symbol TradFi paper risk authority.
///
/// Issues non-`Clone` [`ApprovedOrder`] tokens bound to this gate's private issuer
/// and monotonic [`HaltEpoch`]. Rejects unknown symbols fail-closed, enforces
/// per-symbol notional/position caps and per-cluster gross concentration caps,
/// and preserves sticky session-loss and halt latches.
#[derive(Debug)]
pub struct MultiSymbolRiskGate {
    issuer: Arc<()>,
    config: MultiSymbolRiskConfig,
    initial_equity: i64,
    state: MultiRiskState,
}

impl MultiSymbolRiskGate {
    pub fn new(
        config: MultiSymbolRiskConfig,
        initial_positions: BTreeMap<Symbol, i64>,
        initial_marks: BTreeMap<Symbol, Price>,
        initial_equity_ticks: i64,
        now: Mono,
    ) -> Result<Self, RiskError> {
        if initial_equity_ticks <= 0 {
            return Err(RiskError::InvalidInitialState);
        }
        let mut normalized_positions = BTreeMap::new();
        for symbol in config.instruments.keys() {
            normalized_positions.insert(symbol.clone(), 0);
        }
        for (sym, pos) in initial_positions {
            if !config.instruments.contains_key(&sym) {
                return Err(RiskError::UnknownSymbol);
            }
            normalized_positions.insert(sym, pos);
        }
        for (sym, price) in &initial_marks {
            if !config.instruments.contains_key(sym) {
                return Err(RiskError::UnknownSymbol);
            }
            if price.ticks() == 0 {
                return Err(RiskError::InvalidInitialState);
            }
        }
        let state = MultiRiskState {
            positions: normalized_positions,
            equity: initial_equity_ticks,
            epoch: HaltEpoch::ZERO,
            halted: false,
            loss_latched: false,
            bound_violation: false,
            exhausted: false,
            exposure: ExposureState::Known,
            last_now: now,
            last_decision: None,
            version: 0,
            next_ticket: 0,
            reconciled_version: None,
            orders: BTreeMap::new(),
            active_orders: BTreeSet::new(),
            intent_orders: BTreeMap::new(),
            next_terminal_seq: 0,
            terminal_queue: BTreeMap::new(),
            fills: BTreeMap::new(),
        };
        check_portfolio_bounds(&state, &config, &initial_marks, initial_equity_ticks, None)
            .map_err(|err| match err {
                RiskError::PositionLimit
                | RiskError::NotionalLimit
                | RiskError::ClusterNotionalLimit
                | RiskError::PortfolioNotionalLimit
                | RiskError::MissingMark => RiskError::InvalidInitialState,
                other => other,
            })?;
        Ok(Self {
            issuer: Arc::new(()),
            config,
            initial_equity: initial_equity_ticks,
            state,
        })
    }

    pub fn config(&self) -> &MultiSymbolRiskConfig {
        &self.config
    }

    pub const fn halt_epoch(&self) -> HaltEpoch {
        self.state.epoch
    }

    pub const fn is_halted(&self) -> bool {
        self.state.halted || self.state.loss_latched || self.state.exhausted
    }

    pub fn position_ticks(&self, symbol: &Symbol) -> Option<i64> {
        self.state.positions.get(symbol).copied()
    }

    pub fn snapshot(&self) -> MultiSymbolSnapshot {
        MultiSymbolSnapshot {
            positions: self.state.positions.clone(),
            epoch: self.state.epoch,
            halted: self.is_halted(),
            loss_latched: self.state.loss_latched,
            exposure: self.state.exposure,
            version: self.state.version,
            orders: multi_outstanding(&self.state),
        }
    }

    /// Export durable risk-gate state for crash/restart persistence.
    pub fn export_durable_state(&self) -> MultiSymbolGateState {
        MultiSymbolGateState {
            initial_equity: self.initial_equity,
            positions: self.state.positions.clone(),
            equity: self.state.equity,
            epoch: self.state.epoch.get(),
            halted: self.state.halted,
            loss_latched: self.state.loss_latched,
            bound_violation: self.state.bound_violation,
            exhausted: self.state.exhausted,
            exposure: self.state.exposure,
            last_now: self.state.last_now,
            last_decision: self.state.last_decision,
            version: self.state.version,
            next_ticket: self.state.next_ticket,
            reconciled_version: self.state.reconciled_version,
        }
    }

    /// Restore a [`MultiSymbolRiskGate`] from persisted [`MultiSymbolGateState`].
    ///
    /// Preserves sticky halt/loss latches, `HaltEpoch`, positions, equity, and clocks
    /// without clearing latched faults on restart. Fails closed on unknown symbols or
    /// invalid initial equity.
    pub fn from_durable_state(
        config: MultiSymbolRiskConfig,
        durable: MultiSymbolGateState,
    ) -> Result<Self, RiskError> {
        if durable.initial_equity <= 0 {
            return Err(RiskError::InvalidInitialState);
        }
        let mut normalized_positions = BTreeMap::new();
        for symbol in config.instruments.keys() {
            normalized_positions.insert(symbol.clone(), 0);
        }
        for (sym, pos) in durable.positions {
            if !config.instruments.contains_key(&sym) {
                return Err(RiskError::UnknownSymbol);
            }
            normalized_positions.insert(sym, pos);
        }
        let epoch = halt_epoch_from_u64(durable.epoch)?;
        let state = MultiRiskState {
            positions: normalized_positions,
            equity: durable.equity,
            epoch,
            halted: durable.halted,
            loss_latched: durable.loss_latched,
            bound_violation: durable.bound_violation,
            exhausted: durable.exhausted,
            exposure: durable.exposure,
            last_now: durable.last_now,
            last_decision: durable.last_decision,
            version: durable.version,
            next_ticket: durable.next_ticket,
            reconciled_version: durable.reconciled_version,
            orders: BTreeMap::new(),
            active_orders: BTreeSet::new(),
            intent_orders: BTreeMap::new(),
            next_terminal_seq: 0,
            terminal_queue: BTreeMap::new(),
            fills: BTreeMap::new(),
        };
        Ok(Self {
            issuer: Arc::new(()),
            config,
            initial_equity: durable.initial_equity,
            state,
        })
    }

    /// Total number of order reservations currently retained (active + terminal).
    pub fn retained_order_count(&self) -> usize {
        self.state.orders.len()
    }

    /// Total number of fill receipts currently retained.
    pub fn retained_fill_count(&self) -> usize {
        self.state.fills.len()
    }

    /// Number of non-terminal (`Approved`, `Submitted`, `Unknown`) orders currently active.
    pub fn active_order_count(&self) -> usize {
        self.state.active_orders.len()
    }

    /// Number of retained [`ReservationPhase::Terminal`] orders eligible for compaction.
    pub fn terminal_order_count(&self) -> usize {
        self.state.terminal_queue.len()
    }

    /// Safely prune oldest [`ReservationPhase::Terminal`] orders and their fill receipts
    /// until at most `keep_recent_terminal` terminal orders remain.
    ///
    /// Never prunes any active order or any terminal order belonging to an intent that
    /// still has an active order. Evicts multi-attempt intents atomically once the intent's
    /// newest terminal attempt ages out, strictly preserving retry-quantity invariants,
    /// positions, equity, sticky halt/loss latches, `HaltEpoch`, `version`, and `next_ticket`.
    pub fn compact_terminal_orders(&mut self, keep_recent_terminal: usize) -> usize {
        let mut total_terminal = self.state.terminal_queue.len();
        if total_terminal <= keep_recent_terminal {
            return 0;
        }
        let candidates: Vec<(u64, OrderId)> = self
            .state
            .terminal_queue
            .iter()
            .map(|(&seq, &id)| (seq, id))
            .collect();
        let mut pruned = 0usize;
        let mut skipped_intents: BTreeSet<u128> = BTreeSet::new();

        for (seq, order_id) in candidates {
            if total_terminal <= keep_recent_terminal {
                break;
            }
            let intent = order_id.intent();
            if skipped_intents.contains(&intent) {
                continue;
            }
            let Some(intent_set) = self.state.intent_orders.get(&intent) else {
                continue;
            };
            let has_active = intent_set
                .iter()
                .any(|id| self.state.active_orders.contains(id));
            if has_active {
                skipped_intents.insert(intent);
                continue;
            }
            // Wait until the scan reaches the intent's newest terminal order so a recent
            // retry attempt is never evicted early due to an older attempt's sequence number.
            let max_seq = intent_set
                .iter()
                .filter_map(|id| self.state.orders.get(id).and_then(|r| r.terminal_seq))
                .max();
            if max_seq != Some(seq) {
                continue;
            }
            let intent_ids: Vec<OrderId> = intent_set.iter().copied().collect();
            if total_terminal.saturating_sub(intent_ids.len()) < keep_recent_terminal {
                break;
            }
            for id in intent_ids {
                if let Some(removed) = self.state.orders.remove(&id) {
                    if let Some(t_seq) = removed.terminal_seq {
                        self.state.terminal_queue.remove(&t_seq);
                    }
                    let fill_keys: Vec<FillKey> = self
                        .state
                        .fills
                        .range(
                            FillKey {
                                order: id,
                                fill_id: 0,
                            }..=FillKey {
                                order: id,
                                fill_id: u64::MAX,
                            },
                        )
                        .map(|(k, _)| *k)
                        .collect();
                    for fk in fill_keys {
                        self.state.fills.remove(&fk);
                    }
                    pruned += 1;
                    total_terminal = total_terminal.saturating_sub(1);
                }
            }
            self.state.intent_orders.remove(&intent);
        }
        pruned
    }

    /// Monotonically increments [`HaltEpoch`] and latches halted. Epoch exhaustion
    /// poisons authority permanently instead of wrapping.
    pub fn latch(&mut self, cause: HaltCause) -> HaltEpoch {
        latch_multi_state(&mut self.state, cause);
        self.state.epoch
    }

    /// Observe causal marks and per-symbol accounting. Breaching session loss or
    /// exposure bounds latches the gate monotonically.
    pub fn observe(&mut self, cx: &MultiSymbolRiskContext<'_>) -> Result<(), RiskError> {
        let result = observe_multi_state(&mut self.state, &self.config, self.initial_equity, cx);
        if let Err(error) = result {
            let cause = if error == RiskError::PositionMismatch {
                HaltCause::ReconMismatch
            } else {
                HaltCause::PayloadError
            };
            self.latch(cause);
        }
        result
    }

    /// Validate a multi-symbol order request and issue a single-use, non-`Clone`
    /// [`ApprovedOrder`] stamped with this gate's private issuer and current [`HaltEpoch`].
    pub fn check(
        &mut self,
        request: OrderRequest,
        cx: &MultiSymbolRiskContext<'_>,
    ) -> Result<ApprovedOrder, RiskError> {
        // Fail-closed on unknown symbol before mutating reservations.
        if !self.config.instruments.contains_key(request.symbol()) {
            return Err(RiskError::UnknownSymbol);
        }
        self.observe(cx)?;
        if let Err(error) = check_multi_retry(&self.state, &request, self.config.capacity) {
            if error == RiskError::IdentityConflict {
                self.latch(HaltCause::PayloadError);
            } else if !self.state.orders.contains_key(&request.id()) && error != RiskError::Capacity
            {
                self.record_refusal(request)?;
            }
            return Err(error);
        }
        let decision = allows_multi(&self.state, &self.config, &request, cx);
        if let Err(error) = decision {
            self.record_refusal(request)?;
            return Err(error);
        }
        let ticket = self
            .state
            .next_ticket
            .checked_add(1)
            .ok_or(RiskError::Overflow)?;
        let version = self
            .state
            .version
            .checked_add(1)
            .ok_or(RiskError::Overflow)?;
        let cumulative = zero_qty()?;
        self.state.next_ticket = ticket;
        self.state.version = version;
        self.state.reconciled_version = None;
        let order_id = request.id();
        self.state.orders.insert(
            order_id,
            MultiReservation {
                remaining: request.qty(),
                cumulative,
                phase: ReservationPhase::Approved,
                request: request.clone(),
                ticket,
                terminal: None,
                terminal_seq: None,
            },
        );
        self.state.active_orders.insert(order_id);
        self.state
            .intent_orders
            .entry(order_id.intent())
            .or_default()
            .insert(order_id);
        Ok(ApprovedOrder::issue(
            Arc::clone(&self.issuer),
            request,
            ticket,
            self.state.epoch,
            cx.now,
        ))
    }

    /// Consume an [`ApprovedOrder`] and stage dispatch authorization or definitive refusal.
    pub fn prepare_dispatch(
        &mut self,
        approval: ApprovedOrder,
        cx: &MultiSymbolRiskContext<'_>,
    ) -> Result<MultiPreparedDispatch<'_>, RiskError> {
        if !Arc::ptr_eq(approval.issuer(), &self.issuer) {
            return Err(RiskError::ForeignApproval);
        }
        let record = self
            .state
            .orders
            .get(&approval.request().id())
            .ok_or(RiskError::UnknownOrder)?;
        if record.request != *approval.request() {
            return Err(RiskError::IdentityConflict);
        }
        if record.phase != ReservationPhase::Approved {
            return Err(RiskError::AlreadyDispatched);
        }
        if record.ticket != approval.ticket() {
            return Err(RiskError::StaleApproval);
        }
        let mut next = self.state.clone();
        let observed = observe_multi_state(&mut next, &self.config, self.initial_equity, cx);
        let checked = observed.and_then(|()| {
            if approval.halt_epoch() != next.epoch {
                return Err(RiskError::StaleApproval);
            }
            let age = cx
                .now
                .micros()
                .checked_sub(approval.approved_at().micros())
                .ok_or(RiskError::ClockWentBackwards)?;
            if age > self.config.max_approval_age_us {
                return Err(RiskError::ExpiredApproval);
            }
            allows_multi(&next, &self.config, approval.request(), cx)
        });
        let order_id = approval.request().id();
        let approved_at = approval.approved_at();
        let request = approval.into_request();
        let decision = match checked {
            Ok(()) => {
                let record = next
                    .orders
                    .get_mut(&order_id)
                    .ok_or(RiskError::UnknownOrder)?;
                record.phase = ReservationPhase::Submitted;
                DispatchDecision::Authorized(SpentApproval {
                    request,
                    epoch: next.epoch,
                    approved_at,
                    dispatched_at: cx.now,
                })
            }
            Err(reason) => {
                let zero = zero_qty()?;
                let record = next
                    .orders
                    .get_mut(&order_id)
                    .ok_or(RiskError::UnknownOrder)?;
                record.phase = ReservationPhase::Terminal;
                record.remaining = zero;
                mark_order_terminal(&mut next, order_id)?;
                DispatchDecision::Refused { request, reason }
            }
        };
        bump_multi_version(&mut next)?;
        Ok(MultiPreparedDispatch {
            gate: self,
            next,
            decision,
        })
    }

    /// Stage a batch of priced fills, terminal cuts, or unknown entries across symbols.
    pub fn prepare_settlement(
        &mut self,
        settlements: &[Settlement],
        cx: &MultiSymbolRiskContext<'_>,
        resulting_positions: &BTreeMap<Symbol, i64>,
        resulting_equity_ticks: i64,
    ) -> Result<MultiPreparedSettlement<'_>, RiskError> {
        if settlements.len() > self.config.capacity
            || settlements.iter().any(|entry| {
                matches!(entry, Settlement::Terminal(cut) if cut.receipts.len() > self.config.capacity)
            })
        {
            return Err(RiskError::Capacity);
        }
        let mut next = self.state.clone();
        let result = (|| {
            observe_multi_state(&mut next, &self.config, self.initial_equity, cx)?;
            let mut outcomes = Vec::with_capacity(settlements.len());
            for settlement in settlements {
                outcomes.push(apply_multi_settlement(
                    &mut next,
                    settlement.clone(),
                    self.config.capacity,
                    cx,
                )?);
            }
            verify_positions_match(&next.positions, resulting_positions)?;
            let marks = extract_prices(&cx.marks)?;
            observe_multi_limits(
                &mut next,
                &self.config,
                self.initial_equity,
                &marks,
                resulting_equity_ticks,
            );
            if outcomes
                .iter()
                .any(|outcome| *outcome != SettlementOutcome::Duplicate)
            {
                bump_multi_version(&mut next)?;
            }
            Ok(outcomes)
        })();
        match result {
            Ok(outcomes) => Ok(MultiPreparedSettlement {
                gate: self,
                next,
                outcomes,
            }),
            Err(error) => {
                let cause = if error == RiskError::IncompleteTerminal {
                    HaltCause::UnknownOrder
                } else {
                    HaltCause::PayloadError
                };
                self.latch(cause);
                Err(error)
            }
        }
    }

    /// Reconcile a complete matching multi-symbol cut. Establishes `ExposureState::Known`
    /// without repairing state or clearing a halt latch.
    pub fn reconcile(
        &mut self,
        cut: &MultiSymbolReconciliation,
        cx: &MultiSymbolRiskContext<'_>,
    ) -> Result<(), RiskError> {
        if cut.orders.len() > self.config.capacity {
            return Err(RiskError::Capacity);
        }
        self.observe(cx)?;
        let mut given = cut.orders.clone();
        given.sort_by_key(|row| row.order);
        if verify_positions_match(&self.state.positions, &cut.positions).is_err()
            || given != multi_outstanding(&self.state)
            || given
                .iter()
                .any(|row| row.phase == ReservationPhase::Unknown)
        {
            self.latch(HaltCause::ReconMismatch);
            return Err(RiskError::ReconciliationMismatch);
        }
        self.state.exposure = ExposureState::Known;
        bump_multi_version(&mut self.state)?;
        self.state.reconciled_version = Some(self.state.version);
        Ok(())
    }

    /// Explicit resume after reconciliation. Sticky session loss never clears.
    pub fn resume(
        &mut self,
        epoch: HaltEpoch,
        cx: &MultiSymbolRiskContext<'_>,
    ) -> Result<(), RiskError> {
        if epoch != self.state.epoch {
            return Err(RiskError::EpochMismatch);
        }
        if self.state.exposure != ExposureState::Known
            || self.state.reconciled_version != Some(self.state.version)
        {
            return Err(RiskError::ResetRequiresReconciliation);
        }
        self.observe(cx)?;
        if epoch != self.state.epoch {
            return Err(RiskError::EpochMismatch);
        }
        if self.state.loss_latched {
            return Err(RiskError::LossLatched);
        }
        if self.state.bound_violation || self.state.exhausted {
            return Err(RiskError::Halted);
        }
        self.state.halted = false;
        bump_multi_version(&mut self.state)?;
        Ok(())
    }

    fn record_refusal(&mut self, request: OrderRequest) -> Result<(), RiskError> {
        let order_id = request.id();
        if !self.state.orders.contains_key(&order_id)
            && self.state.orders.len() >= self.config.capacity
        {
            return Err(RiskError::Capacity);
        }
        let zero = zero_qty()?;
        bump_multi_version(&mut self.state)?;
        if let Some(old) = self.state.orders.get(&order_id) {
            if let Some(old_seq) = old.terminal_seq {
                self.state.terminal_queue.remove(&old_seq);
            }
        }
        self.state.orders.insert(
            order_id,
            MultiReservation {
                request,
                remaining: zero,
                cumulative: zero,
                phase: ReservationPhase::Terminal,
                ticket: 0,
                terminal: None,
                terminal_seq: None,
            },
        );
        self.state
            .intent_orders
            .entry(order_id.intent())
            .or_default()
            .insert(order_id);
        mark_order_terminal(&mut self.state, order_id)?;
        Ok(())
    }
}

fn halt_epoch_from_u64(raw: u64) -> Result<HaltEpoch, RiskError> {
    const MAX_RESTORE_EPOCH: u64 = 1_000_000;
    if raw > MAX_RESTORE_EPOCH {
        return Err(RiskError::InvalidInitialState);
    }
    let mut epoch = HaltEpoch::ZERO;
    for _ in 0..raw {
        epoch = epoch.checked_next().ok_or(RiskError::Overflow)?;
    }
    Ok(epoch)
}

fn mark_order_terminal(state: &mut MultiRiskState, order_id: OrderId) -> Result<(), RiskError> {
    state.active_orders.remove(&order_id);
    let seq = state
        .next_terminal_seq
        .checked_add(1)
        .ok_or(RiskError::Overflow)?;
    state.next_terminal_seq = seq;
    let row = state
        .orders
        .get_mut(&order_id)
        .ok_or(RiskError::UnknownOrder)?;
    if let Some(prev_seq) = row.terminal_seq {
        state.terminal_queue.remove(&prev_seq);
    }
    row.terminal_seq = Some(seq);
    state.terminal_queue.insert(seq, order_id);
    Ok(())
}

fn zero_qty() -> Result<Qty, RiskError> {
    Qty::from_ticks(0).map_err(|_| RiskError::Overflow)
}

fn latch_multi_state(state: &mut MultiRiskState, cause: HaltCause) {
    state.halted = true;
    state.reconciled_version = None;
    match state.epoch.checked_next() {
        Some(epoch) => state.epoch = epoch,
        None => state.exhausted = true,
    }
    match cause {
        HaltCause::ReconMismatch
        | HaltCause::UnknownOrder
        | HaltCause::IllegalTransition
        | HaltCause::PayloadError => state.exposure = ExposureState::Unknown,
        HaltCause::Kill | HaltCause::Ban | HaltCause::RiskTrip => {}
    }
    match state.version.checked_add(1) {
        Some(version) => state.version = version,
        None => state.exhausted = true,
    }
}

fn bump_multi_version(state: &mut MultiRiskState) -> Result<(), RiskError> {
    let version = state.version.checked_add(1).ok_or(RiskError::Overflow)?;
    state.version = version;
    state.reconciled_version = None;
    Ok(())
}

fn multi_outstanding(state: &MultiRiskState) -> Vec<ReconciledOrder> {
    state
        .active_orders
        .iter()
        .filter_map(|id| {
            let row = state.orders.get(id)?;
            if row.phase == ReservationPhase::Terminal {
                return None;
            }
            Some(ReconciledOrder {
                order: *id,
                cumulative: row.cumulative,
                remaining: row.remaining,
                phase: row.phase,
            })
        })
        .collect()
}

fn symbol_envelope(
    state: &MultiRiskState,
    symbol: &Symbol,
    except: Option<OrderId>,
) -> ExposureEnvelope {
    let base = i128::from(state.positions.get(symbol).copied().unwrap_or(0));
    let mut low = base;
    let mut high = base;
    for id in &state.active_orders {
        if Some(*id) == except {
            continue;
        }
        let Some(record) = state.orders.get(id) else {
            continue;
        };
        if record.phase == ReservationPhase::Terminal || record.request.symbol() != symbol {
            continue;
        }
        match record.request.side() {
            Side::Buy => high += i128::from(record.remaining.ticks()),
            Side::Sell => low -= i128::from(record.remaining.ticks()),
        }
    }
    ExposureEnvelope {
        low_ticks: low,
        high_ticks: high,
    }
}

fn worst_abs(bounds: ExposureEnvelope) -> Result<i128, RiskError> {
    let low = bounds.low_ticks.checked_abs().ok_or(RiskError::Overflow)?;
    let high = bounds.high_ticks.checked_abs().ok_or(RiskError::Overflow)?;
    Ok(low.max(high))
}

fn verify_positions_match(
    expected: &BTreeMap<Symbol, i64>,
    reported: &BTreeMap<Symbol, i64>,
) -> Result<(), RiskError> {
    for (sym, &pos) in reported {
        let Some(&exp) = expected.get(sym) else {
            return Err(RiskError::UnknownSymbol);
        };
        if pos != exp {
            return Err(RiskError::PositionMismatch);
        }
    }
    for (sym, &exp) in expected {
        let rep = reported.get(sym).copied().unwrap_or(0);
        if rep != exp {
            return Err(RiskError::PositionMismatch);
        }
    }
    Ok(())
}

fn extract_prices(
    marks: &BTreeMap<Symbol, Causal<'_, Price>>,
) -> Result<BTreeMap<Symbol, Price>, RiskError> {
    let mut out = BTreeMap::new();
    for (sym, mark) in marks {
        out.insert(sym.clone(), *mark.value());
    }
    Ok(out)
}

fn check_portfolio_bounds(
    state: &MultiRiskState,
    config: &MultiSymbolRiskConfig,
    marks: &BTreeMap<Symbol, Price>,
    equity_ticks: i64,
    prospective: Option<&OrderRequest>,
) -> Result<(), RiskError> {
    let except = prospective.map(OrderRequest::id);
    let mut cluster_gross: BTreeMap<AssetCluster, i128> = BTreeMap::new();
    let mut portfolio_gross: i128 = 0;

    for (sym, rule) in &config.instruments {
        let mut bounds = symbol_envelope(state, sym, except);
        if let Some(req) = prospective {
            if req.symbol() == sym {
                let qty = i128::from(req.qty().ticks());
                match req.side() {
                    Side::Buy => bounds.high_ticks += qty,
                    Side::Sell => bounds.low_ticks -= qty,
                }
            }
        }
        let max_qty_abs = worst_abs(bounds)?;
        if max_qty_abs == 0 {
            continue;
        }
        if max_qty_abs > i128::from(rule.max_position().ticks()) {
            return Err(RiskError::PositionLimit);
        }
        let mark = marks.get(sym).copied().ok_or(RiskError::MissingMark)?;
        if mark.ticks() == 0 {
            return Err(RiskError::InvalidInitialState);
        }
        let sym_notional = upper_notional(max_qty_abs, mark)?;
        if sym_notional > i128::from(rule.max_notional().ticks()) {
            return Err(RiskError::NotionalLimit);
        }
        let entry = cluster_gross.entry(rule.cluster()).or_insert(0);
        *entry = entry.checked_add(sym_notional).ok_or(RiskError::Overflow)?;
        portfolio_gross = portfolio_gross
            .checked_add(sym_notional)
            .ok_or(RiskError::Overflow)?;
    }

    let eq = i128::from(equity_ticks.max(0));
    for (cluster, gross) in cluster_gross {
        let limit = config
            .cluster_limit(cluster)
            .ok_or(RiskError::InvalidLimits)?;
        if gross > i128::from(limit.max_notional().ticks()) {
            return Err(RiskError::ClusterNotionalLimit);
        }
        let lhs = gross.checked_mul(BPS_I128).ok_or(RiskError::Overflow)?;
        let rhs = eq
            .checked_mul(i128::from(limit.max_share_bps()))
            .ok_or(RiskError::Overflow)?;
        if lhs > rhs {
            return Err(RiskError::ClusterNotionalLimit);
        }
    }

    if portfolio_gross > i128::from(config.max_portfolio_notional().ticks()) {
        return Err(RiskError::PortfolioNotionalLimit);
    }
    Ok(())
}

fn observe_multi_state(
    state: &mut MultiRiskState,
    config: &MultiSymbolRiskConfig,
    initial_equity: i64,
    cx: &MultiSymbolRiskContext<'_>,
) -> Result<(), RiskError> {
    if cx.now < state.last_now
        || state
            .last_decision
            .is_some_and(|at| cx.decision.micros() < at)
    {
        return Err(RiskError::ClockWentBackwards);
    }
    let decision = cx.decision.micros();
    for (sym, mark) in &cx.marks {
        if !config.instruments.contains_key(sym) {
            return Err(RiskError::UnknownSymbol);
        }
        let mark_at = mark.available_ts().micros().micros();
        let age = i128::from(decision.micros()) - i128::from(mark_at);
        if age < 0 {
            return Err(RiskError::FutureMark);
        }
        if age > i128::from(config.max_mark_age_us) {
            return Err(RiskError::StaleMark);
        }
        if mark.value().ticks() == 0 {
            return Err(RiskError::InvalidInitialState);
        }
    }
    verify_positions_match(&state.positions, &cx.positions)?;
    state.last_now = cx.now;
    state.last_decision = Some(decision);
    let marks = extract_prices(&cx.marks)?;
    observe_multi_limits(state, config, initial_equity, &marks, cx.equity_ticks);
    Ok(())
}

fn observe_multi_limits(
    state: &mut MultiRiskState,
    config: &MultiSymbolRiskConfig,
    initial_equity: i64,
    marks: &BTreeMap<Symbol, Price>,
    equity: i64,
) {
    state.equity = equity;
    let loss = i128::from(initial_equity) - i128::from(equity);
    if loss >= i128::from(config.max_session_loss.ticks()) && !state.loss_latched {
        state.loss_latched = true;
        latch_multi_state(state, HaltCause::RiskTrip);
    }
    let breached = check_portfolio_bounds(state, config, marks, equity, None).is_err();
    if breached && !state.bound_violation {
        latch_multi_state(state, HaltCause::RiskTrip);
    }
    state.bound_violation = breached;
}

fn allows_multi(
    state: &MultiRiskState,
    config: &MultiSymbolRiskConfig,
    request: &OrderRequest,
    cx: &MultiSymbolRiskContext<'_>,
) -> Result<(), RiskError> {
    if state.exhausted {
        return Err(RiskError::Overflow);
    }
    if state.exposure != ExposureState::Known {
        return Err(RiskError::ExposureUnknown);
    }
    let rule = config
        .instrument(request.symbol())
        .ok_or(RiskError::UnknownSymbol)?;
    let mark = cx
        .marks
        .get(request.symbol())
        .map(|m| *m.value())
        .ok_or(RiskError::MissingMark)?;

    let bounds = symbol_envelope(state, request.symbol(), Some(request.id()));
    let qty = i128::from(request.qty().ticks());
    let strict = match request.side() {
        Side::Buy => bounds.high_ticks < 0 && bounds.high_ticks + qty <= 0,
        Side::Sell => bounds.low_ticks > 0 && bounds.low_ticks - qty >= 0,
    };
    if request.reduce_only() && !strict {
        return Err(RiskError::NotStrictlyReducing);
    }
    if (state.halted || state.loss_latched) && !request.reduce_only() {
        return Err(RiskError::Halted);
    }
    rule.validate_order(request, mark)?;
    if request.reduce_only() {
        return Ok(());
    }
    let marks = extract_prices(&cx.marks)?;
    check_portfolio_bounds(state, config, &marks, state.equity, Some(request))
}

fn check_multi_retry(
    state: &MultiRiskState,
    request: &OrderRequest,
    capacity: usize,
) -> Result<(), RiskError> {
    if let Some(current) = state.orders.get(&request.id()) {
        if current.request != *request {
            return Err(RiskError::IdentityConflict);
        }
        return match current.phase {
            ReservationPhase::Approved => Ok(()),
            ReservationPhase::Submitted | ReservationPhase::Unknown => {
                Err(RiskError::AlreadyDispatched)
            }
            ReservationPhase::Terminal => Err(RiskError::TerminalOrder),
        };
    }
    if state.orders.len() >= capacity {
        return Err(RiskError::Capacity);
    }
    let previous: Vec<_> = state
        .intent_orders
        .get(&request.id().intent())
        .map(|ids| {
            ids.iter()
                .filter_map(|id| state.orders.get(id))
                .collect::<Vec<_>>()
        })
        .unwrap_or_default();
    let Some(first) = previous.iter().min_by_key(|row| row.request.id().attempt()) else {
        return if request.id().attempt() == 0 {
            Ok(())
        } else {
            Err(RiskError::InvalidRetry)
        };
    };
    let max_attempt = previous
        .iter()
        .map(|row| row.request.id().attempt())
        .max()
        .ok_or(RiskError::InvalidRetry)?;
    let cumulative: i128 = previous
        .iter()
        .map(|row| i128::from(row.cumulative.ticks()))
        .sum();
    let expected = i128::from(first.request.qty().ticks()) - cumulative;
    if previous
        .iter()
        .any(|row| row.phase != ReservationPhase::Terminal)
        || request.id().attempt() != max_attempt.checked_add(1).ok_or(RiskError::Overflow)?
        || request.side() != first.request.side()
        || request.symbol() != first.request.symbol()
        || request.reduce_only() != first.request.reduce_only()
        || i128::from(request.qty().ticks()) != expected
    {
        return Err(RiskError::InvalidRetry);
    }
    Ok(())
}

fn apply_multi_settlement(
    state: &mut MultiRiskState,
    settlement: Settlement,
    capacity: usize,
    cx: &MultiSymbolRiskContext<'_>,
) -> Result<SettlementOutcome, RiskError> {
    match settlement {
        Settlement::Fill(fill) => apply_multi_fill(state, fill, capacity, cx),
        Settlement::Terminal(cut) => apply_multi_terminal(state, cut),
        Settlement::Unknown(id) => apply_multi_unknown(state, id),
    }
}

fn apply_multi_fill(
    state: &mut MultiRiskState,
    fill: FillReceipt,
    capacity: usize,
    cx: &MultiSymbolRiskContext<'_>,
) -> Result<SettlementOutcome, RiskError> {
    if let Some(old) = state.fills.get(&fill.key) {
        return if old == &fill {
            Ok(SettlementOutcome::Duplicate)
        } else {
            Err(RiskError::ReceiptConflict)
        };
    }
    if fill.key.fill_id == 0
        || fill.qty.ticks() == 0
        || fill.price.ticks() == 0
        || fill.at > cx.decision.micros()
    {
        return Err(RiskError::InvalidReceipt);
    }
    if state.fills.len() >= capacity {
        return Err(RiskError::Capacity);
    }
    let row = state
        .orders
        .get_mut(&fill.key.order)
        .ok_or(RiskError::UnknownOrder)?;
    match row.phase {
        ReservationPhase::Submitted | ReservationPhase::Unknown => {}
        ReservationPhase::Approved => return Err(RiskError::AlreadyDispatched),
        ReservationPhase::Terminal => return Err(RiskError::TerminalConflict),
    }
    let remaining_ticks = row
        .remaining
        .ticks()
        .checked_sub(fill.qty.ticks())
        .ok_or(RiskError::Overflow)?;
    let remaining = Qty::from_ticks(remaining_ticks).map_err(|_| RiskError::Overfill)?;
    let cumulative_ticks = row
        .cumulative
        .ticks()
        .checked_add(fill.qty.ticks())
        .ok_or(RiskError::Overflow)?;
    let cumulative = Qty::from_ticks(cumulative_ticks).map_err(|_| RiskError::Overflow)?;
    let symbol = row.request.symbol().clone();
    let side = row.request.side();
    let cur_pos = state.positions.get(&symbol).copied().unwrap_or(0);
    let new_pos = match side {
        Side::Buy => cur_pos.checked_add(fill.qty.ticks()),
        Side::Sell => cur_pos.checked_sub(fill.qty.ticks()),
    }
    .ok_or(RiskError::Overflow)?;
    row.remaining = remaining;
    row.cumulative = cumulative;
    state.positions.insert(symbol, new_pos);
    state.fills.insert(fill.key, fill.clone());
    Ok(SettlementOutcome::Filled(fill))
}

fn apply_multi_terminal(
    state: &mut MultiRiskState,
    mut cut: TerminalEvidence,
) -> Result<SettlementOutcome, RiskError> {
    cut.receipts.sort();
    if let Some(old) = state
        .orders
        .get(&cut.order)
        .and_then(|row| row.terminal.as_ref())
    {
        return if old == &cut {
            Ok(SettlementOutcome::Duplicate)
        } else {
            Err(RiskError::TerminalConflict)
        };
    }
    let row = state
        .orders
        .get(&cut.order)
        .ok_or(RiskError::UnknownOrder)?;
    let wanted: BTreeSet<_> = state
        .fills
        .range(
            FillKey {
                order: cut.order,
                fill_id: 0,
            }..=FillKey {
                order: cut.order,
                fill_id: u64::MAX,
            },
        )
        .map(|(key, _)| *key)
        .collect();
    let given: BTreeSet<_> = cut.receipts.iter().copied().collect();
    if !cut.complete
        || wanted != given
        || given.len() != cut.receipts.len()
        || cut.cumulative != row.cumulative
    {
        return Err(RiskError::IncompleteTerminal);
    }
    if row.phase == ReservationPhase::Terminal {
        return Err(RiskError::TerminalConflict);
    }
    match cut.status {
        TerminalStatus::Filled if row.remaining.ticks() != 0 => {
            return Err(RiskError::IncompleteTerminal);
        }
        TerminalStatus::Rejected if row.cumulative.ticks() != 0 => {
            return Err(RiskError::TerminalConflict);
        }
        TerminalStatus::Filled
        | TerminalStatus::Canceled
        | TerminalStatus::Expired
        | TerminalStatus::Rejected => {}
    }
    let zero = zero_qty()?;
    let row = state
        .orders
        .get_mut(&cut.order)
        .ok_or(RiskError::UnknownOrder)?;
    row.remaining = zero;
    row.phase = ReservationPhase::Terminal;
    row.terminal = Some(cut.clone());
    mark_order_terminal(state, cut.order)?;
    Ok(SettlementOutcome::Terminal(cut))
}

fn apply_multi_unknown(
    state: &mut MultiRiskState,
    id: OrderId,
) -> Result<SettlementOutcome, RiskError> {
    let row = state.orders.get_mut(&id).ok_or(RiskError::UnknownOrder)?;
    match row.phase {
        ReservationPhase::Submitted => row.phase = ReservationPhase::Unknown,
        ReservationPhase::Unknown => return Ok(SettlementOutcome::Duplicate),
        ReservationPhase::Approved | ReservationPhase::Terminal => {
            return Err(RiskError::TerminalConflict);
        }
    }
    latch_multi_state(state, HaltCause::UnknownOrder);
    Ok(SettlementOutcome::Unknown(id))
}
