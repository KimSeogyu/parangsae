//! End-to-end streaming 200-signal TradFi engine wiring `CausalFeed` -> `CausalFrame` ->
//! `evaluate_all_200` -> `RthRegimeClassifier` -> `aggregate_for_symbol` ->
//! `allocate_portfolio` -> `MultiSymbolRiskGate` -> pure-integer next-bar-open execution.

use std::collections::{BTreeMap, BTreeSet};
use std::num::NonZeroUsize;

use parangsae_core::{
    Amount, AvailableTs, BarInterval, DecisionTime, EventTs, Notional, Observation, Price, Qty,
    Ratio, ReceivedTs, RegimeMetrics, RegimeVerdict, ResampledBar, RuleOutput, Side, SignalBundle,
    Symbol, Timestamps, TradFiSession, UtcMicros, VoteValue, BPS_SCALE, SCALE, SIGNAL_SCORE_SCALE,
};
use parangsae_regime::RthRegimeClassifier;
use parangsae_risk::tradfi_gate::MultiSymbolGateState;
use parangsae_risk::{
    AssetCluster as RiskCluster, ClusterLimit, DispatchDecision, ExposureState, FillKey,
    FillReceipt, HaltCause, HaltEpoch, InstrumentRiskRule, Mono, MultiSymbolRiskConfig,
    MultiSymbolRiskContext, MultiSymbolRiskGate, OrderId, OrderRequest, RiskError, Settlement,
    TerminalEvidence, TerminalStatus,
};
use parangsae_signals::{
    evaluate_all_200, evaluate_all_200_into, BasisRow, CausalFeed, CausalFrame, CrossAssetSnapshot,
    FeatureScratch, FundingRow, SignalEvaluation,
};
use parangsae_strategies::{
    aggregate_for_symbol, allocate_portfolio, compute_decision_key, DecisionAttribution,
    DecisionFlatReason, PortfolioAllocation, StrategyDecision, SymbolDecisionInput, TransitionKind,
    ENGINE_VERSION,
};
use serde::{Deserialize, Serialize};

use crate::metrics::{daily_return_tick, max_drawdown, sharpe_of_return_ticks_with_factor};
use crate::tradfi200::types::{
    enforce_tradfi_fence, market_regime_label, target_direction_label, BacktestSummary,
    ExecutedTrade, ExecutionBatch, OpenMarks, PortfolioStepOutcome, SymbolDecisionStep, SymbolSpec,
    TlaTraceEventKind, TlaTraceRecord, TradFi200Config, TradFi200Error,
};
use parangsae_sim::{round_against_trader, Cash};

const BAR_WINDOW_CAP: usize = 256;
const FUNDING_WINDOW_CAP: usize = 256;
const BASIS_WINDOW_CAP: usize = 768;
const XASSET_WINDOW_CAP: usize = 16;
const BPS_I128: i128 = BPS_SCALE as i128;
const DAY_US: i64 = 86_400_000_000;
const RISK_GATE_COMPACT_THRESHOLD: usize = 1024;
const RISK_GATE_KEEP_RECENT_TERMINAL: usize = 256;

/// Version tag embedded in [`TradFi200EngineSnapshot`] so incompatible schemas fail closed.
pub const SNAPSHOT_SCHEMA_VERSION: u32 = 1;

/// Durable idempotency record for one committed `(symbol, decision_key)` decision.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CommittedDecision {
    pub symbol: String,
    pub watermark_seq: u64,
    pub decision_ts_us: i64,
    pub bar_close_time_us: i64,
    pub decision_key: [u8; 32],
    pub target_ticks: i64,
    pub emit_count: u64,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub enum SnapshotBarInterval {
    M1,
    M5,
    M15,
    H1,
    H4,
    D1,
}

impl SnapshotBarInterval {
    const fn from_core(iv: BarInterval) -> Self {
        match iv {
            BarInterval::M1 => Self::M1,
            BarInterval::M5 => Self::M5,
            BarInterval::M15 => Self::M15,
            BarInterval::H1 => Self::H1,
            BarInterval::H4 => Self::H4,
            BarInterval::D1 => Self::D1,
        }
    }

    const fn to_core(self) -> BarInterval {
        match self {
            Self::M1 => BarInterval::M1,
            Self::M5 => BarInterval::M5,
            Self::M15 => BarInterval::M15,
            Self::H1 => BarInterval::H1,
            Self::H4 => BarInterval::H4,
            Self::D1 => BarInterval::D1,
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct BarObsSnapshot {
    pub available_ts_us: i64,
    pub open_time_us: i64,
    pub interval: SnapshotBarInterval,
    pub open_ticks: i64,
    pub high_ticks: i64,
    pub low_ticks: i64,
    pub close_ticks: i64,
    pub volume_ticks: i64,
    pub count: u64,
    pub quote_volume_ticks: Option<i64>,
    pub taker_buy_quote_volume_ticks: Option<i64>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct FundingObsSnapshot {
    pub available_ts_us: i64,
    pub funding_time_us: i64,
    pub rate_ticks: i64,
    pub interval_hours: u8,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct BasisObsSnapshot {
    pub available_ts_us: i64,
    pub timestamp_us: i64,
    pub mark_price_ticks: i64,
    pub index_price_ticks: i64,
    pub last_price_ticks: i64,
    pub spot_price_ticks: Option<i64>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CrossAssetObsSnapshot {
    pub available_ts_us: i64,
    pub beta_resid_bench_ticks: [Option<i64>; 6],
    pub beta_resid_qqq_ticks: [Option<i64>; 2],
    pub beta_resid_bench_h1_21_ticks: Option<i64>,
    pub beta_resid_btc_5d_ticks: Option<i64>,
    pub pair_spread_z_ticks: [Option<i64>; 8],
    pub xsec_rank_ticks: [Option<i64>; 9],
    pub cluster_breadth: u16,
    pub cluster_dispersion_ratio_bps: u32,
    pub crypto_proxy_active_share_bps: u16,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct PendingTargetSnapshot {
    pub decision_ts_us: i64,
    pub target_ticks: i64,
    pub remaining_delay_bars: usize,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct SymbolStreamSnapshot {
    pub bars_m1: Vec<BarObsSnapshot>,
    pub bars_m5: Vec<BarObsSnapshot>,
    pub bars_m15: Vec<BarObsSnapshot>,
    pub bars_h1: Vec<BarObsSnapshot>,
    pub bars_h4: Vec<BarObsSnapshot>,
    pub bars_d1: Vec<BarObsSnapshot>,
    pub funding: Vec<FundingObsSnapshot>,
    pub basis: Vec<BasisObsSnapshot>,
    pub cross_asset: Vec<CrossAssetObsSnapshot>,
    pub last_rth_vol_short_bps: Option<u32>,
    pub last_rth_vol_long_bps: Option<u32>,
    pub prev_target_ticks: i64,
    pub watermark_seq: u64,
    pub last_mark_price: Option<(i64, i64)>,
    pub last_funding_settled_us: Option<i64>,
    pub last_bar_close_us: Option<i64>,
    pub pending_target: Option<PendingTargetSnapshot>,
    pub unsettled_funding_queue: Vec<FundingObsSnapshot>,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct RiskGateSnapshotDto {
    pub initial_equity: i64,
    pub positions: BTreeMap<String, i64>,
    pub equity: i64,
    pub epoch: u64,
    pub halted: bool,
    pub loss_latched: bool,
    pub bound_violation: bool,
    pub exhausted: bool,
    pub exposure_known: bool,
    pub last_now_us: u64,
    pub last_decision_us: Option<i64>,
    pub version: u64,
    pub next_ticket: u64,
    pub reconciled_version: Option<u64>,
}

/// Full durable engine checkpoint persisted atomically by [`crate::tradfi200::TradFi200PaperSession`].
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct TradFi200EngineSnapshot {
    pub schema_version: u32,
    pub initial_equity_ticks: i64,
    pub primary_interval: SnapshotBarInterval,
    pub symbols: BTreeMap<String, SymbolStreamSnapshot>,
    pub benchmark_d1: Vec<BarObsSnapshot>,
    pub benchmark_h1: Vec<BarObsSnapshot>,
    pub qqq_d1: Vec<BarObsSnapshot>,
    pub btc_d1: Vec<BarObsSnapshot>,
    pub risk_gate: RiskGateSnapshotDto,
    pub cash_ticks: i64,
    pub positions_ticks: BTreeMap<String, i64>,
    pub mono_us: u64,
    pub next_intent_id: u128,
    pub next_fill_id: u64,
    pub last_risk_gate_day: Option<i64>,
    pub committed: Vec<CommittedDecision>,
    pub held_ack_keys: Vec<[u8; 32]>,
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
    pub equity_curve: Vec<i64>,
    pub daily_eod: BTreeMap<i64, i64>,
}

#[derive(Clone, Debug)]
struct PendingTarget {
    decision_ts: DecisionTime,
    target_ticks: i64,
    remaining_delay_bars: usize,
}

/// Per-symbol causal stream state, regime tracker, and scratch buffers.
pub struct SymbolStreamState {
    pub spec: SymbolSpec,
    pub bars_m1: CausalFeed<ResampledBar>,
    pub bars_m5: CausalFeed<ResampledBar>,
    pub bars_m15: CausalFeed<ResampledBar>,
    pub bars_h1: CausalFeed<ResampledBar>,
    pub bars_h4: CausalFeed<ResampledBar>,
    pub bars_d1: CausalFeed<ResampledBar>,
    pub funding: CausalFeed<FundingRow>,
    pub basis: CausalFeed<BasisRow>,
    pub cross_asset: CausalFeed<CrossAssetSnapshot>,
    pub scratch: FeatureScratch,
    pub regime: RthRegimeClassifier,
    pub prev_target_ticks: i64,
    pub watermark_seq: u64,
    pub last_mark_price: Option<(UtcMicros, Price)>,
    pub last_funding_settled_us: Option<i64>,
    pub last_bar_close_us: Option<i64>,
    pending_target: Option<PendingTarget>,
    funding_queue: Vec<Observation<FundingRow>>,
    funding_cursor: usize,
    last_bar_ingest: [Option<(i64, i64)>; 6],
    last_funding_ingest: Option<(i64, i64)>,
    last_basis_ingest: Option<(i64, i64)>,
    last_xasset_ingest_avail: Option<i64>,
}

impl SymbolStreamState {
    fn new(spec: SymbolSpec, config: &TradFi200Config) -> Self {
        let mut scratch = FeatureScratch::new();
        scratch.warm_bundle_buffers();
        Self {
            spec,
            bars_m1: CausalFeed::new(nz(BAR_WINDOW_CAP)),
            bars_m5: CausalFeed::new(nz(BAR_WINDOW_CAP)),
            bars_m15: CausalFeed::new(nz(BAR_WINDOW_CAP)),
            bars_h1: CausalFeed::new(nz(BAR_WINDOW_CAP)),
            bars_h4: CausalFeed::new(nz(BAR_WINDOW_CAP)),
            bars_d1: CausalFeed::new(nz(BAR_WINDOW_CAP)),
            funding: CausalFeed::new(nz(FUNDING_WINDOW_CAP)),
            basis: CausalFeed::new(nz(BASIS_WINDOW_CAP)),
            cross_asset: CausalFeed::new(nz(XASSET_WINDOW_CAP)),
            scratch,
            regime: RthRegimeClassifier::new(config.regime),
            prev_target_ticks: 0,
            watermark_seq: 0,
            last_mark_price: None,
            last_funding_settled_us: None,
            last_bar_close_us: None,
            pending_target: None,
            funding_queue: Vec::new(),
            funding_cursor: 0,
            last_bar_ingest: [None; 6],
            last_funding_ingest: None,
            last_basis_ingest: None,
            last_xasset_ingest_avail: None,
        }
    }

    pub fn push_bar(&mut self, obs: Observation<ResampledBar>) -> Result<(), TradFi200Error> {
        let bar = obs.value();
        let open_us = bar.open_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        let close_ts = bar.close_time();
        let close_px = bar.close();
        let iv_idx = interval_slot(bar.interval());
        match bar.interval() {
            BarInterval::M1 => self.bars_m1.push(obs)?,
            BarInterval::M5 => self.bars_m5.push(obs)?,
            BarInterval::M15 => self.bars_m15.push(obs)?,
            BarInterval::H1 => self.bars_h1.push(obs)?,
            BarInterval::H4 => self.bars_h4.push(obs)?,
            BarInterval::D1 => self.bars_d1.push(obs)?,
        }
        self.last_bar_ingest[iv_idx] = Some((open_us, avail_us));
        if self
            .last_mark_price
            .is_none_or(|(prev_ts, _)| close_ts.micros() >= prev_ts.micros())
        {
            self.last_mark_price = Some((close_ts, close_px));
        }
        Ok(())
    }

    pub fn push_bar_idempotent(
        &mut self,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        let bar = obs.value();
        let open_us = bar.open_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        let iv_idx = interval_slot(bar.interval());
        if let Some((prev_open, prev_avail)) = self.last_bar_ingest[iv_idx] {
            if open_us <= prev_open || avail_us < prev_avail {
                return Ok(());
            }
        }
        self.push_bar(obs)
    }

    pub fn push_funding(&mut self, obs: Observation<FundingRow>) -> Result<(), TradFi200Error> {
        let fund_us = obs.value().funding_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        self.funding.push(obs.clone())?;
        self.funding_queue.push(obs);
        self.last_funding_ingest = Some((fund_us, avail_us));
        Ok(())
    }

    pub fn push_funding_idempotent(
        &mut self,
        obs: Observation<FundingRow>,
    ) -> Result<(), TradFi200Error> {
        let fund_us = obs.value().funding_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        if let Some((prev_fund, prev_avail)) = self.last_funding_ingest {
            if fund_us <= prev_fund || avail_us < prev_avail {
                return Ok(());
            }
        }
        self.push_funding(obs)
    }

    pub fn push_basis(&mut self, obs: Observation<BasisRow>) -> Result<(), TradFi200Error> {
        let ts_us = obs.value().timestamp.micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        self.basis.push(obs)?;
        self.last_basis_ingest = Some((ts_us, avail_us));
        Ok(())
    }

    pub fn push_basis_idempotent(
        &mut self,
        obs: Observation<BasisRow>,
    ) -> Result<(), TradFi200Error> {
        let ts_us = obs.value().timestamp.micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        if let Some((prev_ts, prev_avail)) = self.last_basis_ingest {
            if ts_us <= prev_ts || avail_us < prev_avail {
                return Ok(());
            }
        }
        self.push_basis(obs)
    }

    pub fn push_cross_asset(
        &mut self,
        obs: Observation<CrossAssetSnapshot>,
    ) -> Result<(), TradFi200Error> {
        let avail_us = obs.timestamps().available_ts.micros().micros();
        self.cross_asset.push(obs)?;
        self.last_xasset_ingest_avail = Some(avail_us);
        Ok(())
    }

    pub fn push_cross_asset_idempotent(
        &mut self,
        obs: Observation<CrossAssetSnapshot>,
    ) -> Result<(), TradFi200Error> {
        let avail_us = obs.timestamps().available_ts.micros().micros();
        if let Some(prev_avail) = self.last_xasset_ingest_avail {
            if avail_us <= prev_avail {
                return Ok(());
            }
        }
        self.push_cross_asset(obs)
    }
}

const fn interval_slot(iv: BarInterval) -> usize {
    match iv {
        BarInterval::M1 => 0,
        BarInterval::M5 => 1,
        BarInterval::M15 => 2,
        BarInterval::H1 => 3,
        BarInterval::H4 => 4,
        BarInterval::D1 => 5,
    }
}

const fn nz(value: usize) -> NonZeroUsize {
    match NonZeroUsize::new(value) {
        Some(v) => v,
        None => unreachable!(),
    }
}

/// Complete end-to-end streaming 200-signal TradFi engine.
pub struct TradFi200Engine {
    config: TradFi200Config,
    enforce_fence: bool,
    session_loss_bps: u16,
    symbols: BTreeMap<Symbol, SymbolStreamState>,
    benchmark_d1: CausalFeed<ResampledBar>,
    benchmark_h1: CausalFeed<ResampledBar>,
    qqq_d1: CausalFeed<ResampledBar>,
    btc_d1: CausalFeed<ResampledBar>,
    last_bench_ingest: [Option<(i64, i64)>; 4],
    risk_gate: MultiSymbolRiskGate,
    cash_ticks: i64,
    positions_ticks: BTreeMap<Symbol, i64>,
    mono_us: u64,
    next_intent_id: u128,
    next_fill_id: u64,
    last_risk_gate_day: Option<i64>,
    committed_by_key: BTreeMap<[u8; 32], CommittedDecision>,
    committed_by_seq: BTreeMap<(Symbol, u64), CommittedDecision>,
    held_ack_keys: BTreeSet<[u8; 32]>,
    trace_records: Vec<TlaTraceRecord>,
    // Cumulative summary counters
    total_turnover_ticks: i128,
    total_fees_ticks: i64,
    total_slippage_ticks: i64,
    total_funding_ticks: i64,
    bars_evaluated: u64,
    symbol_bars_evaluated: u64,
    trades_executed: u64,
    veto_count: u64,
    standdown_count: u64,
    conflict_count: u64,
    deadband_hold_count: u64,
    abstain_total: u64,
    regime_counts: BTreeMap<String, u64>,
    equity_curve: Vec<Cash>,
    daily_eod: BTreeMap<i64, i64>,
}

impl TradFi200Engine {
    /// Construct a new multi-symbol engine with strict holdout fencing and `MultiSymbolRiskGate`.
    pub fn new(specs: Vec<SymbolSpec>, config: TradFi200Config) -> Result<Self, TradFi200Error> {
        Self::with_options(specs, config, true, 600)
    }

    /// Construct an engine with explicit holdout-fence and session-loss-latch controls.
    ///
    /// Research backtests pass `enforce_fence = true` and `session_loss_bps = 10_000`
    /// so full-horizon MDD is measured without halting prematurely on a single dip.
    pub fn with_options(
        specs: Vec<SymbolSpec>,
        config: TradFi200Config,
        enforce_fence: bool,
        session_loss_bps: u16,
    ) -> Result<Self, TradFi200Error> {
        if specs.is_empty() {
            return Err(TradFi200Error::InvalidConfig("specs must not be empty"));
        }
        if session_loss_bps == 0 || session_loss_bps > BPS_SCALE {
            return Err(TradFi200Error::InvalidConfig(
                "session_loss_bps must be in 1..=10_000",
            ));
        }
        if config.max_mark_age_us == 0 {
            return Err(TradFi200Error::InvalidConfig(
                "max_mark_age_us must be positive",
            ));
        }

        let mut symbols = BTreeMap::new();
        let mut positions = BTreeMap::new();
        for spec in specs {
            let sym = spec.symbol.clone();
            if symbols.contains_key(&sym) {
                return Err(TradFi200Error::DuplicateSymbol(sym.as_str().to_owned()));
            }
            positions.insert(sym.clone(), 0i64);
            symbols.insert(sym, SymbolStreamState::new(spec, &config));
        }

        let risk_cfg = build_multi_risk_config(&symbols, &config, session_loss_bps)?;
        let risk_gate = MultiSymbolRiskGate::new(
            risk_cfg,
            positions.clone(),
            BTreeMap::new(),
            config.initial_equity_ticks,
            Mono::from_micros(0),
        )?;

        Ok(Self {
            config,
            enforce_fence,
            session_loss_bps,
            symbols,
            benchmark_d1: CausalFeed::new(nz(BAR_WINDOW_CAP)),
            benchmark_h1: CausalFeed::new(nz(BAR_WINDOW_CAP)),
            qqq_d1: CausalFeed::new(nz(BAR_WINDOW_CAP)),
            btc_d1: CausalFeed::new(nz(BAR_WINDOW_CAP)),
            last_bench_ingest: [None; 4],
            risk_gate,
            cash_ticks: config.initial_equity_ticks,
            positions_ticks: positions,
            mono_us: 0,
            next_intent_id: 1,
            next_fill_id: 1,
            last_risk_gate_day: None,
            committed_by_key: BTreeMap::new(),
            committed_by_seq: BTreeMap::new(),
            held_ack_keys: BTreeSet::new(),
            trace_records: Vec::new(),
            total_turnover_ticks: 0,
            total_fees_ticks: 0,
            total_slippage_ticks: 0,
            total_funding_ticks: 0,
            bars_evaluated: 0,
            symbol_bars_evaluated: 0,
            trades_executed: 0,
            veto_count: 0,
            standdown_count: 0,
            conflict_count: 0,
            deadband_hold_count: 0,
            abstain_total: 0,
            regime_counts: BTreeMap::new(),
            equity_curve: vec![Cash(config.initial_equity_ticks)],
            daily_eod: BTreeMap::new(),
        })
    }

    pub const fn config(&self) -> &TradFi200Config {
        &self.config
    }

    pub const fn session_loss_bps(&self) -> u16 {
        self.session_loss_bps
    }

    pub fn cash_ticks(&self) -> i64 {
        self.cash_ticks
    }

    pub fn positions_ticks(&self) -> &BTreeMap<Symbol, i64> {
        &self.positions_ticks
    }

    pub fn risk_gate(&self) -> &MultiSymbolRiskGate {
        &self.risk_gate
    }

    /// Monotonically latch a sticky risk halt on the embedded [`MultiSymbolRiskGate`].
    pub fn latch_risk_halt(&mut self, cause: HaltCause) -> HaltEpoch {
        self.risk_gate.latch(cause)
    }

    /// Export a complete lossless snapshot of all engine state (cash, positions,
    /// pending targets, marks, funding cursors, `CausalFeed` warmups, `RthRegimeClassifier`
    /// anchors, `MultiSymbolRiskGate` state/halt latch, and committed decisions).
    pub fn export_snapshot(&self) -> Result<TradFi200EngineSnapshot, TradFi200Error> {
        let mut symbols = BTreeMap::new();
        for (sym, state) in &self.symbols {
            let unsettled_funding_queue = state.funding_queue[state.funding_cursor..]
                .iter()
                .map(funding_obs_to_snapshot)
                .collect();
            symbols.insert(
                sym.as_str().to_owned(),
                SymbolStreamSnapshot {
                    bars_m1: export_bar_feed(&state.bars_m1)?,
                    bars_m5: export_bar_feed(&state.bars_m5)?,
                    bars_m15: export_bar_feed(&state.bars_m15)?,
                    bars_h1: export_bar_feed(&state.bars_h1)?,
                    bars_h4: export_bar_feed(&state.bars_h4)?,
                    bars_d1: export_bar_feed(&state.bars_d1)?,
                    funding: export_funding_feed(&state.funding)?,
                    basis: export_basis_feed(&state.basis)?,
                    cross_asset: export_xasset_feed(&state.cross_asset)?,
                    last_rth_vol_short_bps: state.regime.last_rth_vol_short_bps(),
                    last_rth_vol_long_bps: state.regime.last_rth_vol_long_bps(),
                    prev_target_ticks: state.prev_target_ticks,
                    watermark_seq: state.watermark_seq,
                    last_mark_price: state
                        .last_mark_price
                        .map(|(ts, px)| (ts.micros(), px.ticks())),
                    last_funding_settled_us: state.last_funding_settled_us,
                    last_bar_close_us: state.last_bar_close_us,
                    pending_target: state
                        .pending_target
                        .as_ref()
                        .map(|p| PendingTargetSnapshot {
                            decision_ts_us: p.decision_ts.micros().micros(),
                            target_ticks: p.target_ticks,
                            remaining_delay_bars: p.remaining_delay_bars,
                        }),
                    unsettled_funding_queue,
                },
            );
        }

        let gate_state = self.risk_gate.export_durable_state();
        let risk_gate = RiskGateSnapshotDto {
            initial_equity: gate_state.initial_equity,
            positions: gate_state
                .positions
                .into_iter()
                .map(|(s, p)| (s.as_str().to_owned(), p))
                .collect(),
            equity: gate_state.equity,
            epoch: gate_state.epoch,
            halted: gate_state.halted,
            loss_latched: gate_state.loss_latched,
            bound_violation: gate_state.bound_violation,
            exhausted: gate_state.exhausted,
            exposure_known: gate_state.exposure == ExposureState::Known,
            last_now_us: gate_state.last_now.micros(),
            last_decision_us: gate_state.last_decision.map(UtcMicros::micros),
            version: gate_state.version,
            next_ticket: gate_state.next_ticket,
            reconciled_version: gate_state.reconciled_version,
        };

        let mut committed: Vec<CommittedDecision> =
            self.committed_by_seq.values().cloned().collect();
        committed.sort_by(|a, b| {
            a.symbol
                .cmp(&b.symbol)
                .then_with(|| a.watermark_seq.cmp(&b.watermark_seq))
        });

        Ok(TradFi200EngineSnapshot {
            schema_version: SNAPSHOT_SCHEMA_VERSION,
            initial_equity_ticks: self.config.initial_equity_ticks,
            primary_interval: SnapshotBarInterval::from_core(self.config.primary_interval),
            symbols,
            benchmark_d1: export_bar_feed(&self.benchmark_d1)?,
            benchmark_h1: export_bar_feed(&self.benchmark_h1)?,
            qqq_d1: export_bar_feed(&self.qqq_d1)?,
            btc_d1: export_bar_feed(&self.btc_d1)?,
            risk_gate,
            cash_ticks: self.cash_ticks,
            positions_ticks: self
                .positions_ticks
                .iter()
                .map(|(s, &p)| (s.as_str().to_owned(), p))
                .collect(),
            mono_us: self.mono_us,
            next_intent_id: self.next_intent_id,
            next_fill_id: self.next_fill_id,
            last_risk_gate_day: self.last_risk_gate_day,
            committed,
            held_ack_keys: self.held_ack_keys.iter().copied().collect(),
            total_turnover_ticks: self.total_turnover_ticks,
            total_fees_ticks: self.total_fees_ticks,
            total_slippage_ticks: self.total_slippage_ticks,
            total_funding_ticks: self.total_funding_ticks,
            bars_evaluated: self.bars_evaluated,
            symbol_bars_evaluated: self.symbol_bars_evaluated,
            trades_executed: self.trades_executed,
            veto_count: self.veto_count,
            standdown_count: self.standdown_count,
            conflict_count: self.conflict_count,
            deadband_hold_count: self.deadband_hold_count,
            abstain_total: self.abstain_total,
            regime_counts: self.regime_counts.clone(),
            equity_curve: self.equity_curve.iter().map(|c| c.0).collect(),
            daily_eod: self.daily_eod.clone(),
        })
    }

    /// Restore full engine state atomically from a persisted [`TradFi200EngineSnapshot`].
    ///
    /// Validates schema version, config compatibility, symbol universe, and position
    /// parity between the engine and risk gate before mutating `self`.
    pub fn restore_snapshot(
        &mut self,
        snapshot: TradFi200EngineSnapshot,
    ) -> Result<(), TradFi200Error> {
        if snapshot.schema_version != SNAPSHOT_SCHEMA_VERSION {
            return Err(TradFi200Error::Io(format!(
                "unsupported snapshot schema version {}",
                snapshot.schema_version
            )));
        }
        if snapshot.initial_equity_ticks != self.config.initial_equity_ticks {
            return Err(TradFi200Error::InvalidConfig(
                "snapshot initial_equity_ticks mismatches engine config",
            ));
        }
        if snapshot.primary_interval.to_core() != self.config.primary_interval {
            return Err(TradFi200Error::InvalidConfig(
                "snapshot primary_interval mismatches engine config",
            ));
        }

        // Validate symbol universe and build restored per-symbol states first (atomic swap).
        let mut restored_symbols: BTreeMap<Symbol, SymbolStreamState> = BTreeMap::new();
        for (sym, existing) in &self.symbols {
            restored_symbols.insert(
                sym.clone(),
                SymbolStreamState::new(existing.spec.clone(), &self.config),
            );
        }
        for (sym_str, snap) in snapshot.symbols {
            let sym = Symbol::new(&sym_str)
                .map_err(|_| TradFi200Error::UnknownSymbol(sym_str.clone()))?;
            let state = restored_symbols
                .get_mut(&sym)
                .ok_or_else(|| TradFi200Error::UnknownSymbol(sym_str.clone()))?;

            for bar_snap in snap
                .bars_m1
                .into_iter()
                .chain(snap.bars_m5)
                .chain(snap.bars_m15)
                .chain(snap.bars_h1)
                .chain(snap.bars_h4)
                .chain(snap.bars_d1)
            {
                let obs = bar_obs_from_snapshot(&bar_snap)?;
                state.push_bar(obs)?;
            }
            for fund_snap in snap.funding {
                let obs = funding_obs_from_snapshot(&fund_snap)?;
                let fund_us = obs.value().funding_time().micros();
                let avail_us = obs.timestamps().available_ts.micros().micros();
                state.funding.push(obs)?;
                state.last_funding_ingest = Some((fund_us, avail_us));
            }
            state.funding_queue.clear();
            state.funding_cursor = 0;
            for fund_snap in snap.unsettled_funding_queue {
                let obs = funding_obs_from_snapshot(&fund_snap)?;
                state.funding_queue.push(obs);
            }
            for basis_snap in snap.basis {
                let obs = basis_obs_from_snapshot(&basis_snap)?;
                state.push_basis(obs)?;
            }
            for xasset_snap in snap.cross_asset {
                let obs = xasset_obs_from_snapshot(&xasset_snap);
                state.push_cross_asset(obs)?;
            }

            // Restore RthRegimeClassifier RTH volatility anchors losslessly.
            match (snap.last_rth_vol_short_bps, snap.last_rth_vol_long_bps) {
                (Some(short), Some(long)) => {
                    let seed = RegimeMetrics {
                        gk_vol_short_bps: short,
                        gk_vol_long_bps: long,
                        efficiency_ratio_bps: 0,
                        vov_z_scaled: 0,
                        dispersion_ratio_bps: 0,
                        basis_abs_bps: 0,
                    };
                    let _ = state.regime.classify(
                        DecisionTime::from_micros(UtcMicros::from_micros(0)),
                        TradFiSession::RthLiquid,
                        &seed,
                    )?;
                }
                (None, None) => {}
                _ => {
                    return Err(TradFi200Error::Io(
                        "corrupt snapshot: partial regime rth vol anchor".to_owned(),
                    ));
                }
            }

            state.prev_target_ticks = snap.prev_target_ticks;
            state.watermark_seq = snap.watermark_seq;
            state.last_mark_price = match snap.last_mark_price {
                Some((ts, px_ticks)) => {
                    let px = Price::from_ticks(px_ticks).map_err(|_| {
                        TradFi200Error::Io("corrupt snapshot: invalid last_mark_price".to_owned())
                    })?;
                    Some((UtcMicros::from_micros(ts), px))
                }
                None => None,
            };
            state.last_funding_settled_us = snap.last_funding_settled_us;
            state.last_bar_close_us = snap.last_bar_close_us;
            state.pending_target = snap.pending_target.map(|p| PendingTarget {
                decision_ts: DecisionTime::from_micros(UtcMicros::from_micros(p.decision_ts_us)),
                target_ticks: p.target_ticks,
                remaining_delay_bars: p.remaining_delay_bars,
            });
        }

        // Restore benchmark feeds.
        let mut benchmark_d1 = CausalFeed::new(nz(BAR_WINDOW_CAP));
        let mut benchmark_h1 = CausalFeed::new(nz(BAR_WINDOW_CAP));
        let mut qqq_d1 = CausalFeed::new(nz(BAR_WINDOW_CAP));
        let mut btc_d1 = CausalFeed::new(nz(BAR_WINDOW_CAP));
        let mut last_bench_ingest = [None; 4];

        for (slot, (rows, feed)) in [
            (snapshot.benchmark_d1, &mut benchmark_d1),
            (snapshot.benchmark_h1, &mut benchmark_h1),
            (snapshot.qqq_d1, &mut qqq_d1),
            (snapshot.btc_d1, &mut btc_d1),
        ]
        .into_iter()
        .enumerate()
        {
            for bar_snap in rows {
                let obs = bar_obs_from_snapshot(&bar_snap)?;
                let open_us = obs.value().open_time().micros();
                let avail_us = obs.timestamps().available_ts.micros().micros();
                feed.push(obs)?;
                last_bench_ingest[slot] = Some((open_us, avail_us));
            }
        }

        // Restore engine positions and risk gate state, enforcing strict position parity.
        let mut restored_positions = BTreeMap::new();
        for sym in self.symbols.keys() {
            restored_positions.insert(sym.clone(), 0i64);
        }
        for (sym_str, pos) in snapshot.positions_ticks {
            let sym = Symbol::new(&sym_str)
                .map_err(|_| TradFi200Error::UnknownSymbol(sym_str.clone()))?;
            if !restored_positions.contains_key(&sym) {
                return Err(TradFi200Error::UnknownSymbol(sym_str));
            }
            restored_positions.insert(sym, pos);
        }

        let mut gate_positions = BTreeMap::new();
        for (sym_str, pos) in snapshot.risk_gate.positions {
            let sym = Symbol::new(&sym_str)
                .map_err(|_| TradFi200Error::UnknownSymbol(sym_str.clone()))?;
            if !restored_positions.contains_key(&sym) {
                return Err(TradFi200Error::UnknownSymbol(sym_str));
            }
            gate_positions.insert(sym, pos);
        }
        for (sym, &eng_pos) in &restored_positions {
            let gate_pos = gate_positions.get(sym).copied().unwrap_or(0);
            if gate_pos != eng_pos {
                return Err(TradFi200Error::Risk(RiskError::PositionMismatch));
            }
        }

        let durable_gate = MultiSymbolGateState {
            initial_equity: snapshot.risk_gate.initial_equity,
            positions: gate_positions,
            equity: snapshot.risk_gate.equity,
            epoch: snapshot.risk_gate.epoch,
            halted: snapshot.risk_gate.halted,
            loss_latched: snapshot.risk_gate.loss_latched,
            bound_violation: snapshot.risk_gate.bound_violation,
            exhausted: snapshot.risk_gate.exhausted,
            exposure: if snapshot.risk_gate.exposure_known {
                ExposureState::Known
            } else {
                ExposureState::Unknown
            },
            last_now: Mono::from_micros(snapshot.risk_gate.last_now_us),
            last_decision: snapshot
                .risk_gate
                .last_decision_us
                .map(UtcMicros::from_micros),
            version: snapshot.risk_gate.version,
            next_ticket: snapshot.risk_gate.next_ticket,
            reconciled_version: snapshot.risk_gate.reconciled_version,
        };
        let restored_gate =
            MultiSymbolRiskGate::from_durable_state(self.risk_gate.config().clone(), durable_gate)?;

        // Restore committed decision indices.
        let mut committed_by_key = BTreeMap::new();
        let mut committed_by_seq = BTreeMap::new();
        for rec in snapshot.committed {
            let sym = Symbol::new(&rec.symbol)
                .map_err(|_| TradFi200Error::UnknownSymbol(rec.symbol.clone()))?;
            let state = restored_symbols
                .get_mut(&sym)
                .ok_or_else(|| TradFi200Error::UnknownSymbol(rec.symbol.clone()))?;
            if rec.watermark_seq > state.watermark_seq {
                state.watermark_seq = rec.watermark_seq;
                state.prev_target_ticks = rec.target_ticks;
            }
            committed_by_seq.insert((sym, rec.watermark_seq), rec.clone());
            committed_by_key.insert(rec.decision_key, rec);
        }

        let equity_curve = if snapshot.equity_curve.is_empty() {
            vec![Cash(self.config.initial_equity_ticks)]
        } else {
            snapshot.equity_curve.into_iter().map(Cash).collect()
        };

        // Commit all validated restored components atomically.
        self.symbols = restored_symbols;
        self.benchmark_d1 = benchmark_d1;
        self.benchmark_h1 = benchmark_h1;
        self.qqq_d1 = qqq_d1;
        self.btc_d1 = btc_d1;
        self.last_bench_ingest = last_bench_ingest;
        self.risk_gate = restored_gate;
        self.cash_ticks = snapshot.cash_ticks;
        self.positions_ticks = restored_positions;
        self.mono_us = snapshot.mono_us;
        self.next_intent_id = snapshot.next_intent_id;
        self.next_fill_id = snapshot.next_fill_id;
        self.last_risk_gate_day = snapshot.last_risk_gate_day;
        self.committed_by_key = committed_by_key;
        self.committed_by_seq = committed_by_seq;
        self.held_ack_keys = snapshot.held_ack_keys.into_iter().collect();
        self.total_turnover_ticks = snapshot.total_turnover_ticks;
        self.total_fees_ticks = snapshot.total_fees_ticks;
        self.total_slippage_ticks = snapshot.total_slippage_ticks;
        self.total_funding_ticks = snapshot.total_funding_ticks;
        self.bars_evaluated = snapshot.bars_evaluated;
        self.symbol_bars_evaluated = snapshot.symbol_bars_evaluated;
        self.trades_executed = snapshot.trades_executed;
        self.veto_count = snapshot.veto_count;
        self.standdown_count = snapshot.standdown_count;
        self.conflict_count = snapshot.conflict_count;
        self.deadband_hold_count = snapshot.deadband_hold_count;
        self.abstain_total = snapshot.abstain_total;
        self.regime_counts = snapshot.regime_counts;
        self.equity_curve = equity_curve;
        self.daily_eod = snapshot.daily_eod;
        Ok(())
    }

    pub fn committed_decisions(&self) -> &BTreeMap<[u8; 32], CommittedDecision> {
        &self.committed_by_key
    }

    pub fn trace_records(&self) -> &[TlaTraceRecord] {
        &self.trace_records
    }

    /// Export all recorded TLA+ trace events as raw JSONL for `signal-trace-check.sh`.
    pub fn export_trace_jsonl(&self) -> Result<String, TradFi200Error> {
        let mut out = String::new();
        for rec in &self.trace_records {
            let line =
                serde_json::to_string(rec).map_err(|err| TradFi200Error::Io(err.to_string()))?;
            out.push_str(&line);
            out.push('\n');
        }
        Ok(out)
    }

    /// Restore previously committed decisions after a crash/restart so replayed bars
    /// or re-evaluated unacknowledged epochs converge idempotently with zero duplicate orders.
    pub fn restore_committed(
        &mut self,
        records: impl IntoIterator<Item = CommittedDecision>,
    ) -> Result<(), TradFi200Error> {
        for rec in records {
            let sym = Symbol::new(&rec.symbol)
                .map_err(|_| TradFi200Error::UnknownSymbol(rec.symbol.clone()))?;
            let state = self
                .symbols
                .get_mut(&sym)
                .ok_or_else(|| TradFi200Error::UnknownSymbol(rec.symbol.clone()))?;
            if rec.watermark_seq >= state.watermark_seq {
                state.watermark_seq = rec.watermark_seq;
                state.prev_target_ticks = rec.target_ticks;
            }
            self.committed_by_seq
                .insert((sym, rec.watermark_seq), rec.clone());
            self.committed_by_key.insert(rec.decision_key, rec);
        }
        Ok(())
    }

    /// Push a symbol bar observation into its interval feed (enforcing the TradFi holdout fence).
    pub fn push_bar(
        &mut self,
        symbol: &Symbol,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.value().open_time())?;
            enforce_tradfi_fence(obs.value().close_time())?;
        }
        let state = self
            .symbols
            .get_mut(symbol)
            .ok_or_else(|| TradFi200Error::UnknownSymbol(symbol.as_str().to_owned()))?;
        state.push_bar(obs)
    }

    /// Push a symbol bar observation idempotently (dropping already-ingested bars
    /// with `open_time <= last_open_time` or `available_ts < last_available_ts`).
    pub fn push_bar_idempotent(
        &mut self,
        symbol: &Symbol,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.value().open_time())?;
            enforce_tradfi_fence(obs.value().close_time())?;
        }
        let state = self
            .symbols
            .get_mut(symbol)
            .ok_or_else(|| TradFi200Error::UnknownSymbol(symbol.as_str().to_owned()))?;
        state.push_bar_idempotent(obs)
    }

    pub fn push_funding(
        &mut self,
        symbol: &Symbol,
        obs: Observation<FundingRow>,
    ) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.value().funding_time())?;
        }
        let state = self
            .symbols
            .get_mut(symbol)
            .ok_or_else(|| TradFi200Error::UnknownSymbol(symbol.as_str().to_owned()))?;
        state.push_funding(obs)
    }

    pub fn push_funding_idempotent(
        &mut self,
        symbol: &Symbol,
        obs: Observation<FundingRow>,
    ) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.value().funding_time())?;
        }
        let state = self
            .symbols
            .get_mut(symbol)
            .ok_or_else(|| TradFi200Error::UnknownSymbol(symbol.as_str().to_owned()))?;
        state.push_funding_idempotent(obs)
    }

    pub fn push_basis(
        &mut self,
        symbol: &Symbol,
        obs: Observation<BasisRow>,
    ) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.value().timestamp)?;
        }
        let state = self
            .symbols
            .get_mut(symbol)
            .ok_or_else(|| TradFi200Error::UnknownSymbol(symbol.as_str().to_owned()))?;
        state.push_basis(obs)
    }

    pub fn push_basis_idempotent(
        &mut self,
        symbol: &Symbol,
        obs: Observation<BasisRow>,
    ) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.value().timestamp)?;
        }
        let state = self
            .symbols
            .get_mut(symbol)
            .ok_or_else(|| TradFi200Error::UnknownSymbol(symbol.as_str().to_owned()))?;
        state.push_basis_idempotent(obs)
    }

    pub fn push_cross_asset(
        &mut self,
        symbol: &Symbol,
        obs: Observation<CrossAssetSnapshot>,
    ) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.timestamps().available_ts.micros())?;
        }
        let state = self
            .symbols
            .get_mut(symbol)
            .ok_or_else(|| TradFi200Error::UnknownSymbol(symbol.as_str().to_owned()))?;
        state.push_cross_asset(obs)
    }

    pub fn push_cross_asset_idempotent(
        &mut self,
        symbol: &Symbol,
        obs: Observation<CrossAssetSnapshot>,
    ) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.timestamps().available_ts.micros())?;
        }
        let state = self
            .symbols
            .get_mut(symbol)
            .ok_or_else(|| TradFi200Error::UnknownSymbol(symbol.as_str().to_owned()))?;
        state.push_cross_asset_idempotent(obs)
    }

    pub fn push_benchmark_d1(
        &mut self,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.value().close_time())?;
        }
        let open_us = obs.value().open_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        self.benchmark_d1.push(obs)?;
        self.last_bench_ingest[0] = Some((open_us, avail_us));
        Ok(())
    }

    pub fn push_benchmark_d1_idempotent(
        &mut self,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        let open_us = obs.value().open_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        if let Some((prev_open, prev_avail)) = self.last_bench_ingest[0] {
            if open_us <= prev_open || avail_us < prev_avail {
                return Ok(());
            }
        }
        self.push_benchmark_d1(obs)
    }

    pub fn push_benchmark_h1(
        &mut self,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.value().close_time())?;
        }
        let open_us = obs.value().open_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        self.benchmark_h1.push(obs)?;
        self.last_bench_ingest[1] = Some((open_us, avail_us));
        Ok(())
    }

    pub fn push_benchmark_h1_idempotent(
        &mut self,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        let open_us = obs.value().open_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        if let Some((prev_open, prev_avail)) = self.last_bench_ingest[1] {
            if open_us <= prev_open || avail_us < prev_avail {
                return Ok(());
            }
        }
        self.push_benchmark_h1(obs)
    }

    pub fn push_qqq_d1(&mut self, obs: Observation<ResampledBar>) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.value().close_time())?;
        }
        let open_us = obs.value().open_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        self.qqq_d1.push(obs)?;
        self.last_bench_ingest[2] = Some((open_us, avail_us));
        Ok(())
    }

    pub fn push_qqq_d1_idempotent(
        &mut self,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        let open_us = obs.value().open_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        if let Some((prev_open, prev_avail)) = self.last_bench_ingest[2] {
            if open_us <= prev_open || avail_us < prev_avail {
                return Ok(());
            }
        }
        self.push_qqq_d1(obs)
    }

    pub fn push_btc_d1(&mut self, obs: Observation<ResampledBar>) -> Result<(), TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(obs.value().close_time())?;
        }
        let open_us = obs.value().open_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        self.btc_d1.push(obs)?;
        self.last_bench_ingest[3] = Some((open_us, avail_us));
        Ok(())
    }

    pub fn push_btc_d1_idempotent(
        &mut self,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        let open_us = obs.value().open_time().micros();
        let avail_us = obs.timestamps().available_ts.micros().micros();
        if let Some((prev_open, prev_avail)) = self.last_bench_ingest[3] {
            if open_us <= prev_open || avail_us < prev_avail {
                return Ok(());
            }
        }
        self.push_btc_d1(obs)
    }

    /// Evaluate the 200-signal bank directly into a stack-resident [`SignalEvaluation`]
    /// for one symbol at `decision` (zero heap allocation inside the 200-signal loop).
    pub fn evaluate_symbol_stack(
        &mut self,
        symbol: &Symbol,
        decision: DecisionTime,
    ) -> Result<SignalEvaluation, TradFi200Error> {
        let state = self
            .symbols
            .get_mut(symbol)
            .ok_or_else(|| TradFi200Error::UnknownSymbol(symbol.as_str().to_owned()))?;
        eval_symbol_into(
            state,
            &self.benchmark_d1,
            &self.benchmark_h1,
            &self.qqq_d1,
            &self.btc_d1,
            self.config.primary_interval,
            decision,
        )
    }

    /// Evaluate all 200 signals, classify regime, aggregate, and commit (with idempotency)
    /// for a single symbol at `decision`.
    pub fn evaluate_symbol_step(
        &mut self,
        symbol: &Symbol,
        decision: DecisionTime,
        event_kind: TlaTraceEventKind,
    ) -> Result<SymbolDecisionStep, TradFi200Error> {
        let (bundle, verdict) = {
            let state = self
                .symbols
                .get_mut(symbol)
                .ok_or_else(|| TradFi200Error::UnknownSymbol(symbol.as_str().to_owned()))?;
            let (raw_bundle, _metrics) = eval_symbol_bundle(
                state,
                &self.benchmark_d1,
                &self.benchmark_h1,
                &self.qqq_d1,
                &self.btc_d1,
                self.config.primary_interval,
                decision,
            )?;
            let bundle = if self.config.rule_filter_enabled {
                raw_bundle
            } else {
                strip_rule_filters(&raw_bundle)?
            };
            let decision_key = compute_decision_key(
                ENGINE_VERSION,
                symbol.as_str(),
                bundle.decision_ts(),
                bundle.bar_close_time(),
                self.config.aggregation.config_id(),
            );
            let verdict = if self.committed_by_key.contains_key(&decision_key) {
                // Replaying an already-committed bar must not overwrite live RTH vol anchors.
                let mut scratch_regime = state.regime;
                scratch_regime.classify_bundle(&bundle)?
            } else {
                state.regime.classify_bundle(&bundle)?
            };
            (bundle, verdict)
        };
        self.commit_symbol_bundle(symbol, bundle, verdict, event_kind)
    }

    /// Commit an already-evaluated `(SignalBundle, RegimeVerdict)` through Stage 1-4 aggregation
    /// and deterministic `decision_key` idempotency.
    ///
    /// Used by both `evaluate_symbol_step`, the fast batch sweep, and TLA+ trace tests.
    pub fn commit_symbol_bundle(
        &mut self,
        symbol: &Symbol,
        bundle: SignalBundle,
        verdict: RegimeVerdict,
        event_kind: TlaTraceEventKind,
    ) -> Result<SymbolDecisionStep, TradFi200Error> {
        let state = self
            .symbols
            .get_mut(symbol)
            .ok_or_else(|| TradFi200Error::UnknownSymbol(symbol.as_str().to_owned()))?;

        let decision_key = compute_decision_key(
            ENGINE_VERSION,
            symbol.as_str(),
            bundle.decision_ts(),
            bundle.bar_close_time(),
            self.config.aggregation.config_id(),
        );

        // Check idempotency against durable committed decisions.
        if let Some(existing) = self.committed_by_key.get(&decision_key).cloned() {
            let replayed_decision = if self.config.conflict_deadband_enabled {
                aggregate_for_symbol(
                    symbol,
                    &bundle,
                    &verdict,
                    &self.config.aggregation,
                    state.prev_target_ticks,
                )?
            } else {
                naive_equal_vote_decision(symbol, &bundle, &verdict, &self.config.aggregation)?
            };
            // Preserve immutable committed target across crash replays and duplicate ingress.
            let final_target = existing.target_ticks;
            let mut attr = replayed_decision.attribution().clone();
            attr.final_target_ticks = final_target;
            let immutable = StrategyDecision::new(
                existing.decision_key,
                replayed_decision.decision_ts(),
                replayed_decision.bar_close_time(),
                replayed_decision.interval(),
                replayed_decision.session(),
                replayed_decision.regime(),
                final_target,
                false,
                attr,
            )?;

            let trace_event = if matches!(event_kind, TlaTraceEventKind::CrashReplayAfterCommit)
                || self.held_ack_keys.remove(&decision_key)
            {
                TlaTraceEventKind::CrashReplayAfterCommit
            } else {
                TlaTraceEventKind::DuplicateReplay
            };

            if self.config.record_tla_trace {
                self.trace_records.push(TlaTraceRecord::from_decision(
                    symbol,
                    existing.watermark_seq,
                    &verdict,
                    &immutable,
                    trace_event,
                    Some(target_direction_label(existing.target_ticks)),
                    Some(existing.emit_count),
                ));
            }

            return Ok(SymbolDecisionStep {
                symbol: symbol.clone(),
                watermark_seq: existing.watermark_seq,
                bundle,
                verdict,
                decision: immutable,
                duplicate_suppressed: true,
            });
        }

        let decision = if self.config.conflict_deadband_enabled {
            aggregate_for_symbol(
                symbol,
                &bundle,
                &verdict,
                &self.config.aggregation,
                state.prev_target_ticks,
            )?
        } else {
            naive_equal_vote_decision(symbol, &bundle, &verdict, &self.config.aggregation)?
        };

        state.watermark_seq = state
            .watermark_seq
            .checked_add(1)
            .ok_or(TradFi200Error::ArithmeticOverflow)?;
        let seq = state.watermark_seq;
        state.prev_target_ticks = decision.target_ticks();
        state.last_bar_close_us = Some(bundle.bar_close_time().micros());

        let record = CommittedDecision {
            symbol: symbol.as_str().to_owned(),
            watermark_seq: seq,
            decision_ts_us: decision.decision_ts().micros().micros(),
            bar_close_time_us: decision.bar_close_time().micros(),
            decision_key: decision.decision_key(),
            target_ticks: decision.target_ticks(),
            emit_count: 1,
        };
        self.committed_by_key
            .insert(decision.decision_key(), record.clone());
        self.committed_by_seq.insert((symbol.clone(), seq), record);

        if matches!(event_kind, TlaTraceEventKind::CommitHoldAck) {
            self.held_ack_keys.insert(decision.decision_key());
        }

        // Update diagnostic counters.
        self.symbol_bars_evaluated = self.symbol_bars_evaluated.saturating_add(1);
        let attr = decision.attribution();
        self.abstain_total = self
            .abstain_total
            .saturating_add(u64::from(attr.total_abstain_votes));
        *self
            .regime_counts
            .entry(market_regime_label(verdict.regime()).to_owned())
            .or_insert(0) += 1;
        match decision.flat_reason() {
            Some(DecisionFlatReason::RuleVeto(_)) => {
                self.veto_count = self.veto_count.saturating_add(1);
            }
            Some(DecisionFlatReason::SessionClosed | DecisionFlatReason::RegimeStandDown) => {
                self.standdown_count = self.standdown_count.saturating_add(1);
            }
            Some(DecisionFlatReason::SignalConflict { .. }) => {
                self.conflict_count = self.conflict_count.saturating_add(1);
            }
            Some(DecisionFlatReason::HoldDeadband) => {
                self.deadband_hold_count = self.deadband_hold_count.saturating_add(1);
            }
            _ => {}
        }

        if self.config.record_tla_trace {
            let emit_event = match event_kind {
                TlaTraceEventKind::CommitHoldAck => TlaTraceEventKind::CommitHoldAck,
                _ => TlaTraceEventKind::Commit,
            };
            self.trace_records.push(TlaTraceRecord::from_decision(
                symbol,
                seq,
                &verdict,
                &decision,
                emit_event,
                Some(target_direction_label(decision.target_ticks())),
                Some(1),
            ));
        }

        Ok(SymbolDecisionStep {
            symbol: symbol.clone(),
            watermark_seq: seq,
            bundle,
            verdict,
            decision,
            duplicate_suppressed: false,
        })
    }

    /// Execute any pending next-bar-open rebalances at `open_ts` using `opens`
    /// (`symbol -> (open_price, bar_count)`), routing every order through `MultiSymbolRiskGate`.
    pub fn execute_pending_at_open(
        &mut self,
        open_ts: UtcMicros,
        opens: &OpenMarks,
    ) -> Result<ExecutionBatch, TradFi200Error> {
        if self.enforce_fence {
            enforce_tradfi_fence(open_ts)?;
        }

        // First collect executable symbols (tradable bar `count > 0`, delay reached).
        let mut ready: Vec<(Symbol, i64, Price)> = Vec::new();
        for (sym, state) in &mut self.symbols {
            let Some(&(open_px, bar_count)) = opens.get(sym) else {
                continue;
            };
            if bar_count == 0 || open_px.ticks() <= 0 {
                continue;
            }
            if let Some(pending) = state.pending_target.as_mut() {
                if open_ts.micros() < pending.decision_ts.micros().micros() {
                    continue;
                }
                if pending.remaining_delay_bars > 0 {
                    pending.remaining_delay_bars -= 1;
                    continue;
                }
                let target_ticks = pending.target_ticks;
                state.pending_target = None;
                ready.push((sym.clone(), target_ticks, open_px));
            }
        }

        if ready.is_empty() {
            return Ok(ExecutionBatch::default());
        }

        // Build causal marks snapshot for all symbols with known marks.
        let exec_decision = DecisionTime::from_micros(open_ts);
        let mut mark_obs: BTreeMap<Symbol, Observation<Price>> = BTreeMap::new();
        let mut raw_marks: BTreeMap<Symbol, Price> = BTreeMap::new();
        for (sym, state) in &self.symbols {
            if let Some(&(open_px, _)) = opens.get(sym) {
                raw_marks.insert(sym.clone(), open_px);
                mark_obs.insert(
                    sym.clone(),
                    Observation::new(
                        Timestamps {
                            event_ts: EventTs::from_micros(open_ts),
                            available_ts: AvailableTs::from_micros(open_ts),
                            received_ts: parangsae_core::ReceivedTs::from_micros(open_ts),
                        },
                        open_px,
                    ),
                );
            } else if let Some((ts, px)) = state.last_mark_price {
                if ts.micros() <= open_ts.micros() {
                    raw_marks.insert(sym.clone(), px);
                    mark_obs.insert(
                        sym.clone(),
                        Observation::new(
                            Timestamps {
                                event_ts: EventTs::from_micros(ts),
                                available_ts: AvailableTs::from_micros(ts),
                                received_ts: parangsae_core::ReceivedTs::from_micros(ts),
                            },
                            px,
                        ),
                    );
                }
            }
        }

        let current_equity = self.mark_to_market_equity(&raw_marks)?;
        if current_equity <= 0 {
            return Ok(ExecutionBatch::default());
        }

        // In full-horizon research backtests (`session_loss_bps == 10_000`), roll the
        // per-session MultiSymbolRiskGate on UTC day boundaries with exact live positions
        // and equity so retained terminal order history stays O(orders/day) instead of O(N^2).
        // Live paper sessions (`session_loss_bps < 10_000`) NEVER rotate so sticky latches persist.
        if self.session_loss_bps == BPS_SCALE && !self.risk_gate.is_halted() {
            let exec_day = open_ts.micros().div_euclid(DAY_US);
            if self.last_risk_gate_day != Some(exec_day) {
                let mut valid_marks = BTreeMap::new();
                for (sym, &pos) in &self.positions_ticks {
                    if pos != 0 {
                        if let Some(&px) = raw_marks.get(sym) {
                            valid_marks.insert(sym.clone(), px);
                        }
                    }
                }
                if let Ok(fresh_gate) = MultiSymbolRiskGate::new(
                    self.risk_gate.config().clone(),
                    self.positions_ticks.clone(),
                    valid_marks,
                    current_equity,
                    Mono::from_micros(self.mono_us),
                ) {
                    self.risk_gate = fresh_gate;
                    self.last_risk_gate_day = Some(exec_day);
                }
            }
        }

        // Execute reducing orders before increasing orders so freed cluster/gross headroom is available.
        ready.sort_by_key(|(sym, target_ticks, open_px)| {
            let cur_pos = self.positions_ticks.get(sym).copied().unwrap_or(0);
            let desired = desired_position_ticks(
                current_equity,
                *target_ticks,
                *open_px,
                self.risk_gate
                    .config()
                    .instrument(sym)
                    .map_or(100_000, InstrumentRiskRule::step_size_ticks),
            )
            .unwrap_or(0);
            let reducing = desired.abs() < cur_pos.abs() || (desired == 0 && cur_pos != 0);
            (!reducing, sym.clone())
        });

        let mut trades = Vec::new();
        let mut total_fees: i64 = 0;
        let mut total_slip: i64 = 0;
        let mut total_turnover: i64 = 0;
        let mut approvals: usize = 0;
        let mut refusals: usize = 0;

        for (sym, target_ticks, open_px) in ready {
            let Some(rule) = self.risk_gate.config().instrument(&sym).cloned() else {
                continue;
            };
            let cur_pos = self.positions_ticks.get(&sym).copied().unwrap_or(0);
            let desired_pos = desired_position_ticks(
                current_equity,
                target_ticks,
                open_px,
                rule.step_size_ticks(),
            )?;
            let delta = desired_pos
                .checked_sub(cur_pos)
                .ok_or(TradFi200Error::ArithmeticOverflow)?;
            if delta == 0 {
                continue;
            }
            let side = if delta > 0 { Side::Buy } else { Side::Sell };
            let abs_delta = delta
                .checked_abs()
                .ok_or(TradFi200Error::ArithmeticOverflow)?;
            if abs_delta < rule.min_qty().ticks() {
                continue;
            }
            let qty = Qty::from_ticks(abs_delta).map_err(|_| TradFi200Error::ArithmeticOverflow)?;
            let reduce_only = (cur_pos > 0 && delta < 0 && desired_pos >= 0)
                || (cur_pos < 0 && delta > 0 && desired_pos <= 0);

            // Check min notional before hitting risk gate on non-reducing opens.
            let raw_notional = notional_ticks(abs_delta, open_px)?;
            if !reduce_only && raw_notional < rule.min_notional().ticks() {
                continue;
            }

            let order_id = OrderId::new(self.next_intent_id, 0)?;
            self.next_intent_id = self.next_intent_id.saturating_add(1);
            let request = OrderRequest::new(order_id, sym.clone(), side, qty, reduce_only)?;

            // Safely compact aged terminal orders in long-running live paper sessions
            // without rotating the gate (sticky halt/loss latches stay intact).
            if self.risk_gate.terminal_order_count() >= RISK_GATE_COMPACT_THRESHOLD {
                self.risk_gate
                    .compact_terminal_orders(RISK_GATE_KEEP_RECENT_TERMINAL);
            }

            self.mono_us = self.mono_us.saturating_add(1);
            let equity_now = self.mark_to_market_equity(&raw_marks)?;
            let causal_marks = build_causal_marks(&mark_obs, exec_decision);
            let cx = MultiSymbolRiskContext {
                now: Mono::from_micros(self.mono_us),
                decision: exec_decision,
                marks: causal_marks,
                positions: self.positions_ticks.clone(),
                equity_ticks: equity_now,
            };

            let approval = match self.risk_gate.check(request, &cx) {
                Ok(app) => {
                    approvals += 1;
                    app
                }
                Err(_) => {
                    refusals += 1;
                    continue;
                }
            };

            self.mono_us = self.mono_us.saturating_add(1);
            let causal_marks_disp = build_causal_marks(&mark_obs, exec_decision);
            let cx_disp = MultiSymbolRiskContext {
                now: Mono::from_micros(self.mono_us),
                decision: exec_decision,
                marks: causal_marks_disp,
                positions: self.positions_ticks.clone(),
                equity_ticks: equity_now,
            };
            let prepared_disp = self.risk_gate.prepare_dispatch(approval, &cx_disp)?;
            let dispatched = prepared_disp.commit();
            let DispatchDecision::Authorized(spent) = dispatched else {
                refusals += 1;
                continue;
            };

            // Conservative adverse fill price & fee accounting (pure integer).
            let slip_ticks = bps_cost_ceil(raw_notional, self.config.costs.slippage.0)?;
            let fee_ticks = bps_cost_ceil(raw_notional, self.config.costs.taker_fee.0)?;
            let fill_px = apply_slippage_price(open_px, side, self.config.costs.slippage.0)?;
            let signed_cash_delta = match side {
                Side::Buy => {
                    -(raw_notional
                        .checked_add(slip_ticks)
                        .and_then(|v| v.checked_add(fee_ticks))
                        .ok_or(TradFi200Error::ArithmeticOverflow)?)
                }
                Side::Sell => raw_notional
                    .checked_sub(slip_ticks)
                    .and_then(|v| v.checked_sub(fee_ticks))
                    .ok_or(TradFi200Error::ArithmeticOverflow)?,
            };

            let next_cash = self
                .cash_ticks
                .checked_add(signed_cash_delta)
                .ok_or(TradFi200Error::ArithmeticOverflow)?;
            let next_pos = cur_pos
                .checked_add(delta)
                .ok_or(TradFi200Error::ArithmeticOverflow)?;
            let mut next_positions = self.positions_ticks.clone();
            next_positions.insert(sym.clone(), next_pos);
            let next_equity = equity_from_parts(next_cash, &next_positions, &raw_marks)?;

            let fill_key = FillKey {
                order: spent.request.id(),
                fill_id: self.next_fill_id,
            };
            self.next_fill_id = self.next_fill_id.saturating_add(1);
            let fee_amount = Amount::from_ticks(fee_ticks.max(0))
                .map_err(|_| TradFi200Error::ArithmeticOverflow)?;
            let receipt = FillReceipt {
                key: fill_key,
                qty,
                price: fill_px,
                fee: fee_amount,
                at: open_ts,
            };
            let terminal = TerminalEvidence {
                order: spent.request.id(),
                status: TerminalStatus::Filled,
                cumulative: qty,
                receipts: vec![fill_key],
                complete: true,
            };
            let settlements = [Settlement::Fill(receipt), Settlement::Terminal(terminal)];

            self.mono_us = self.mono_us.saturating_add(1);
            let causal_marks_settle = build_causal_marks(&mark_obs, exec_decision);
            let cx_settle = MultiSymbolRiskContext {
                now: Mono::from_micros(self.mono_us),
                decision: exec_decision,
                marks: causal_marks_settle,
                positions: self.positions_ticks.clone(),
                equity_ticks: equity_now,
            };
            let prepared_settle = self.risk_gate.prepare_settlement(
                &settlements,
                &cx_settle,
                &next_positions,
                next_equity,
            )?;
            prepared_settle.commit();

            self.cash_ticks = next_cash;
            self.positions_ticks = next_positions;
            total_fees = total_fees
                .checked_add(fee_ticks)
                .ok_or(TradFi200Error::ArithmeticOverflow)?;
            total_slip = total_slip
                .checked_add(slip_ticks)
                .ok_or(TradFi200Error::ArithmeticOverflow)?;
            total_turnover = total_turnover
                .checked_add(raw_notional)
                .ok_or(TradFi200Error::ArithmeticOverflow)?;
            self.total_fees_ticks = self
                .total_fees_ticks
                .checked_add(fee_ticks)
                .ok_or(TradFi200Error::ArithmeticOverflow)?;
            self.total_slippage_ticks = self
                .total_slippage_ticks
                .checked_add(slip_ticks)
                .ok_or(TradFi200Error::ArithmeticOverflow)?;
            self.total_turnover_ticks = self
                .total_turnover_ticks
                .checked_add(i128::from(raw_notional))
                .ok_or(TradFi200Error::ArithmeticOverflow)?;
            self.trades_executed = self.trades_executed.saturating_add(1);

            trades.push(ExecutedTrade {
                symbol: sym.as_str().to_owned(),
                fill_ts_us: open_ts.micros(),
                delta_qty_ticks: delta,
                fill_price_ticks: fill_px.ticks(),
                notional_ticks: raw_notional,
                fee_ticks,
                slippage_ticks: slip_ticks,
                new_position_ticks: next_pos,
            });
        }

        if self.risk_gate.terminal_order_count() > RISK_GATE_COMPACT_THRESHOLD {
            self.risk_gate
                .compact_terminal_orders(RISK_GATE_KEEP_RECENT_TERMINAL);
        }

        Ok(ExecutionBatch {
            trades,
            fee_ticks: total_fees,
            slippage_ticks: total_slip,
            turnover_ticks: total_turnover,
            risk_approvals: approvals,
            risk_refusals: refusals,
        })
    }

    /// Settle all newly available funding rows (`available_ts <= decision`) against current
    /// open perpetual positions. Positive funding rate transfers cash from longs to shorts.
    pub fn settle_funding_up_to(&mut self, decision: DecisionTime) -> Result<i64, TradFi200Error> {
        let mut total_funding_pnl: i64 = 0;
        let decision_us = decision.micros().micros();
        for (sym, state) in &mut self.symbols {
            if !state.spec.meta.is_perp {
                continue;
            }
            let pos = self.positions_ticks.get(sym).copied().unwrap_or(0);
            while state.funding_cursor < state.funding_queue.len() {
                let obs = &state.funding_queue[state.funding_cursor];
                if obs.timestamps().available_ts.micros().micros() > decision_us {
                    break;
                }
                let row = obs.value();
                state.funding_cursor += 1;
                if state
                    .last_funding_settled_us
                    .is_some_and(|prev| row.funding_time().micros() <= prev)
                {
                    continue;
                }
                state.last_funding_settled_us = Some(row.funding_time().micros());
                if pos == 0 {
                    continue;
                }
                let Some((_, mark_px)) = state.last_mark_price else {
                    continue;
                };
                // Long pays positive funding; short receives positive funding.
                // cash_flow = -pos * mark * rate / (SCALE * SCALE)
                let signed_notional = (i128::from(pos) * i128::from(mark_px.ticks())) / SCALE;
                let numer = -(signed_notional
                    .checked_mul(i128::from(row.rate().ticks()))
                    .ok_or(TradFi200Error::ArithmeticOverflow)?);
                let cash_flow = round_against_trader(numer, SCALE, false)?;
                let cash_flow_i64 =
                    i64::try_from(cash_flow).map_err(|_| TradFi200Error::ArithmeticOverflow)?;
                self.cash_ticks = self
                    .cash_ticks
                    .checked_add(cash_flow_i64)
                    .ok_or(TradFi200Error::ArithmeticOverflow)?;
                total_funding_pnl = total_funding_pnl
                    .checked_add(cash_flow_i64)
                    .ok_or(TradFi200Error::ArithmeticOverflow)?;
                self.total_funding_ticks = self
                    .total_funding_ticks
                    .checked_add(cash_flow_i64)
                    .ok_or(TradFi200Error::ArithmeticOverflow)?;
            }
            if state.funding_cursor >= 256 {
                state.funding_queue.drain(..state.funding_cursor);
                state.funding_cursor = 0;
            }
        }
        Ok(total_funding_pnl)
    }

    /// Evaluate all `active_symbols` at `decision`, apply portfolio cluster/gross caps,
    /// settle available funding, queue next-bar-open rebalances, and record daily EOD equity.
    pub fn evaluate_portfolio(
        &mut self,
        decision: DecisionTime,
        active_symbols: &[Symbol],
        opens_for_pending: Option<(UtcMicros, &OpenMarks)>,
    ) -> Result<PortfolioStepOutcome, TradFi200Error> {
        let exec = if let Some((open_ts, opens)) = opens_for_pending {
            self.execute_pending_at_open(open_ts, opens)?
        } else {
            ExecutionBatch::default()
        };

        let funding_pnl_ticks = self.settle_funding_up_to(decision)?;

        let mut decisions = BTreeMap::new();
        for sym in active_symbols {
            let step = self.evaluate_symbol_step(sym, decision, TlaTraceEventKind::Commit)?;
            decisions.insert(sym.clone(), step);
        }

        let allocation = self.allocate_and_queue(decision, &decisions)?;
        let all_duplicates =
            !decisions.is_empty() && decisions.values().all(|step| step.duplicate_suppressed);
        let marks = self.current_marks_map();
        let equity_ticks = self.mark_to_market_equity(&marks)?;
        if !(all_duplicates && exec.trades.is_empty() && funding_pnl_ticks == 0) {
            self.bars_evaluated = self.bars_evaluated.saturating_add(1);
            self.equity_curve.push(Cash(equity_ticks));
            let day_idx = decision.micros().micros().div_euclid(DAY_US);
            self.daily_eod.insert(day_idx, equity_ticks);
        }

        Ok(PortfolioStepOutcome {
            decision_ts: decision,
            decisions,
            allocation,
            executed_trades: exec.trades,
            equity_ticks,
            cash_ticks: self.cash_ticks,
            funding_pnl_ticks,
            fee_cost_ticks: exec.fee_ticks,
            slippage_cost_ticks: exec.slippage_ticks,
            turnover_notional_ticks: exec.turnover_ticks,
            risk_halted: self.risk_gate.is_halted(),
            risk_approvals: exec.risk_approvals,
            risk_refusals: exec.risk_refusals,
        })
    }

    /// Apply portfolio caps to precomputed per-symbol decisions (used by fast batch sweep too)
    /// and queue non-duplicate target updates for next-bar-open execution.
    pub(crate) fn apply_precomputed_step(
        &mut self,
        decision: DecisionTime,
        bundles_and_verdicts: &[(Symbol, SignalBundle, RegimeVerdict)],
        opens_for_pending: Option<(UtcMicros, &OpenMarks)>,
        close_marks: &BTreeMap<Symbol, Price>,
    ) -> Result<PortfolioStepOutcome, TradFi200Error> {
        let exec = if let Some((open_ts, opens)) = opens_for_pending {
            self.execute_pending_at_open(open_ts, opens)?
        } else {
            ExecutionBatch::default()
        };

        for (sym, &px) in close_marks {
            if let Some(state) = self.symbols.get_mut(sym) {
                state.last_mark_price = Some((decision.micros(), px));
            }
        }

        let funding_pnl_ticks = self.settle_funding_up_to(decision)?;

        let mut decisions = BTreeMap::new();
        for (sym, raw_bundle, verdict) in bundles_and_verdicts {
            let bundle = if self.config.rule_filter_enabled {
                raw_bundle.clone()
            } else {
                strip_rule_filters(raw_bundle)?
            };
            let step =
                self.commit_symbol_bundle(sym, bundle, *verdict, TlaTraceEventKind::Commit)?;
            decisions.insert(sym.clone(), step);
        }

        let allocation = self.allocate_and_queue(decision, &decisions)?;
        let all_duplicates =
            !decisions.is_empty() && decisions.values().all(|step| step.duplicate_suppressed);
        let marks = self.current_marks_map();
        let equity_ticks = self.mark_to_market_equity(&marks)?;
        if !(all_duplicates && exec.trades.is_empty() && funding_pnl_ticks == 0) {
            self.bars_evaluated = self.bars_evaluated.saturating_add(1);
            self.equity_curve.push(Cash(equity_ticks));
            let day_idx = decision.micros().micros().div_euclid(DAY_US);
            self.daily_eod.insert(day_idx, equity_ticks);
        }

        Ok(PortfolioStepOutcome {
            decision_ts: decision,
            decisions,
            allocation,
            executed_trades: exec.trades,
            equity_ticks,
            cash_ticks: self.cash_ticks,
            funding_pnl_ticks,
            fee_cost_ticks: exec.fee_ticks,
            slippage_cost_ticks: exec.slippage_ticks,
            turnover_notional_ticks: exec.turnover_ticks,
            risk_halted: self.risk_gate.is_halted(),
            risk_approvals: exec.risk_approvals,
            risk_refusals: exec.risk_refusals,
        })
    }

    fn allocate_and_queue(
        &mut self,
        decision: DecisionTime,
        decisions: &BTreeMap<Symbol, SymbolDecisionStep>,
    ) -> Result<PortfolioAllocation, TradFi200Error> {
        let mut inputs = Vec::with_capacity(decisions.len());
        for (sym, step) in decisions {
            let state = self
                .symbols
                .get(sym)
                .ok_or_else(|| TradFi200Error::UnknownSymbol(sym.as_str().to_owned()))?;
            inputs.push(SymbolDecisionInput {
                symbol: sym,
                cluster: state.spec.strategy_cluster(),
                decision: &step.decision,
            });
        }
        let allocation = allocate_portfolio(&inputs, &self.config.portfolio_caps)?;

        for alloc in &allocation.targets {
            let Some(step) = decisions.get(&alloc.symbol) else {
                continue;
            };
            if step.duplicate_suppressed {
                continue;
            }
            if let Some(state) = self.symbols.get_mut(&alloc.symbol) {
                state.pending_target = Some(PendingTarget {
                    decision_ts: decision,
                    target_ticks: alloc.allocated_target_ticks,
                    remaining_delay_bars: self.config.fill_delay_bars,
                });
            }
        }
        Ok(allocation)
    }

    fn current_marks_map(&self) -> BTreeMap<Symbol, Price> {
        let mut marks = BTreeMap::new();
        for (sym, state) in &self.symbols {
            if let Some((_, px)) = state.last_mark_price {
                marks.insert(sym.clone(), px);
            }
        }
        marks
    }

    fn mark_to_market_equity(
        &self,
        marks: &BTreeMap<Symbol, Price>,
    ) -> Result<i64, TradFi200Error> {
        equity_from_parts(self.cash_ticks, &self.positions_ticks, marks)
    }

    /// Compute pure fixed-point summary statistics across the completed equity curve.
    pub fn summary(&self) -> Result<BacktestSummary, TradFi200Error> {
        let initial = self.config.initial_equity_ticks;
        let final_eq = self.equity_curve.last().map_or(initial, |cash| cash.0);
        let net_return_ticks = i64::try_from(
            (i128::from(final_eq) - i128::from(initial))
                .checked_mul(SCALE)
                .ok_or(TradFi200Error::ArithmeticOverflow)?
                / i128::from(initial),
        )
        .map_err(|_| TradFi200Error::ArithmeticOverflow)?;
        let mdd = max_drawdown(&self.equity_curve)?.ticks();

        let daily_equity_ticks: Vec<(i64, i64)> =
            self.daily_eod.iter().map(|(&d, &eq)| (d, eq)).collect();
        let mut daily_return_ticks = Vec::with_capacity(daily_equity_ticks.len());
        if let Some(&(_, first_eq)) = daily_equity_ticks.first() {
            daily_return_ticks.push(daily_return_tick(initial, first_eq)?);
            for pair in daily_equity_ticks.windows(2) {
                daily_return_ticks.push(daily_return_tick(pair[0].1, pair[1].1)?);
            }
        }
        let (sharpe_daily, sharpe_252) =
            sharpe_of_return_ticks_with_factor(&daily_return_ticks, 252)?;
        let (_, sharpe_365) = sharpe_of_return_ticks_with_factor(&daily_return_ticks, 365)?;

        Ok(BacktestSummary {
            initial_equity_ticks: initial,
            final_equity_ticks: final_eq,
            net_return_ticks,
            max_drawdown_ticks: mdd,
            sharpe_daily_ticks: sharpe_daily.map(|r| r.ticks()),
            sharpe_ann_252_ticks: sharpe_252.map(|r| r.ticks()),
            sharpe_ann_365_ticks: sharpe_365.map(|r| r.ticks()),
            total_turnover_ticks: self.total_turnover_ticks,
            total_fees_ticks: self.total_fees_ticks,
            total_slippage_ticks: self.total_slippage_ticks,
            total_funding_ticks: self.total_funding_ticks,
            bars_evaluated: self.bars_evaluated,
            symbol_bars_evaluated: self.symbol_bars_evaluated,
            trades_executed: self.trades_executed,
            veto_count: self.veto_count,
            standdown_count: self.standdown_count,
            conflict_count: self.conflict_count,
            deadband_hold_count: self.deadband_hold_count,
            abstain_total: self.abstain_total,
            regime_counts: self.regime_counts.clone(),
            daily_equity_ticks,
            daily_return_ticks,
        })
    }
}

pub(crate) fn eval_symbol_bundle(
    state: &mut SymbolStreamState,
    benchmark_d1: &CausalFeed<ResampledBar>,
    benchmark_h1: &CausalFeed<ResampledBar>,
    qqq_d1: &CausalFeed<ResampledBar>,
    btc_d1: &CausalFeed<ResampledBar>,
    primary_interval: BarInterval,
    decision: DecisionTime,
) -> Result<(SignalBundle, parangsae_core::RegimeMetrics), TradFi200Error> {
    let w_m1 = (!state.bars_m1.is_empty())
        .then(|| state.bars_m1.window_at(decision))
        .transpose()?;
    let w_m5 = (!state.bars_m5.is_empty())
        .then(|| state.bars_m5.window_at(decision))
        .transpose()?;
    let w_m15 = (!state.bars_m15.is_empty())
        .then(|| state.bars_m15.window_at(decision))
        .transpose()?;
    let w_h1 = (!state.bars_h1.is_empty())
        .then(|| state.bars_h1.window_at(decision))
        .transpose()?;
    let w_h4 = (!state.bars_h4.is_empty())
        .then(|| state.bars_h4.window_at(decision))
        .transpose()?;
    let w_d1 = (!state.bars_d1.is_empty())
        .then(|| state.bars_d1.window_at(decision))
        .transpose()?;
    let w_fund = (!state.funding.is_empty())
        .then(|| state.funding.window_at(decision))
        .transpose()?;
    let w_basis = (!state.basis.is_empty())
        .then(|| state.basis.window_at(decision))
        .transpose()?;
    let w_xasset = (!state.cross_asset.is_empty())
        .then(|| state.cross_asset.window_at(decision))
        .transpose()?;
    let w_bench_d1 = (!benchmark_d1.is_empty())
        .then(|| benchmark_d1.window_at(decision))
        .transpose()?;
    let w_bench_h1 = (!benchmark_h1.is_empty())
        .then(|| benchmark_h1.window_at(decision))
        .transpose()?;
    let w_qqq_d1 = (!qqq_d1.is_empty())
        .then(|| qqq_d1.window_at(decision))
        .transpose()?;
    let w_btc_d1 = (!btc_d1.is_empty())
        .then(|| btc_d1.window_at(decision))
        .transpose()?;

    let mut builder = CausalFrame::builder(decision, primary_interval, state.spec.meta)
        .dividend_windows(&state.spec.dividend_windows);
    if let Some(ref w) = w_m1 {
        if !w.is_empty() {
            builder = builder.bars_m1(w);
        }
    }
    if let Some(ref w) = w_m5 {
        if !w.is_empty() {
            builder = builder.bars_m5(w);
        }
    }
    if let Some(ref w) = w_m15 {
        if !w.is_empty() {
            builder = builder.bars_m15(w);
        }
    }
    if let Some(ref w) = w_h1 {
        if !w.is_empty() {
            builder = builder.bars_h1(w);
        }
    }
    if let Some(ref w) = w_h4 {
        if !w.is_empty() {
            builder = builder.bars_h4(w);
        }
    }
    if let Some(ref w) = w_d1 {
        if !w.is_empty() {
            builder = builder.bars_d1(w);
        }
    }
    if let Some(ref w) = w_fund {
        if !w.is_empty() {
            builder = builder.funding(w);
        }
    }
    if let Some(ref w) = w_basis {
        if !w.is_empty() {
            builder = builder.basis(w);
        }
    }
    if let Some(ref w) = w_xasset {
        if !w.is_empty() {
            builder = builder.cross_asset(w);
        }
    }
    if let Some(ref w) = w_bench_d1 {
        if !w.is_empty() {
            builder = builder.benchmark_d1(w);
        }
    }
    if let Some(ref w) = w_bench_h1 {
        if !w.is_empty() {
            builder = builder.benchmark_h1(w);
        }
    }
    if let Some(ref w) = w_qqq_d1 {
        if !w.is_empty() {
            builder = builder.qqq_d1(w);
        }
    }
    if let Some(ref w) = w_btc_d1 {
        if !w.is_empty() {
            builder = builder.btc_d1(w);
        }
    }

    let frame = builder.build()?;
    Ok(evaluate_all_200(&frame, &mut state.scratch)?)
}

fn eval_symbol_into(
    state: &mut SymbolStreamState,
    benchmark_d1: &CausalFeed<ResampledBar>,
    benchmark_h1: &CausalFeed<ResampledBar>,
    qqq_d1: &CausalFeed<ResampledBar>,
    btc_d1: &CausalFeed<ResampledBar>,
    primary_interval: BarInterval,
    decision: DecisionTime,
) -> Result<SignalEvaluation, TradFi200Error> {
    let w_m1 = (!state.bars_m1.is_empty())
        .then(|| state.bars_m1.window_at(decision))
        .transpose()?;
    let w_m5 = (!state.bars_m5.is_empty())
        .then(|| state.bars_m5.window_at(decision))
        .transpose()?;
    let w_m15 = (!state.bars_m15.is_empty())
        .then(|| state.bars_m15.window_at(decision))
        .transpose()?;
    let w_h1 = (!state.bars_h1.is_empty())
        .then(|| state.bars_h1.window_at(decision))
        .transpose()?;
    let w_h4 = (!state.bars_h4.is_empty())
        .then(|| state.bars_h4.window_at(decision))
        .transpose()?;
    let w_d1 = (!state.bars_d1.is_empty())
        .then(|| state.bars_d1.window_at(decision))
        .transpose()?;
    let w_fund = (!state.funding.is_empty())
        .then(|| state.funding.window_at(decision))
        .transpose()?;
    let w_basis = (!state.basis.is_empty())
        .then(|| state.basis.window_at(decision))
        .transpose()?;
    let w_xasset = (!state.cross_asset.is_empty())
        .then(|| state.cross_asset.window_at(decision))
        .transpose()?;
    let w_bench_d1 = (!benchmark_d1.is_empty())
        .then(|| benchmark_d1.window_at(decision))
        .transpose()?;
    let w_bench_h1 = (!benchmark_h1.is_empty())
        .then(|| benchmark_h1.window_at(decision))
        .transpose()?;
    let w_qqq_d1 = (!qqq_d1.is_empty())
        .then(|| qqq_d1.window_at(decision))
        .transpose()?;
    let w_btc_d1 = (!btc_d1.is_empty())
        .then(|| btc_d1.window_at(decision))
        .transpose()?;

    let mut builder = CausalFrame::builder(decision, primary_interval, state.spec.meta)
        .dividend_windows(&state.spec.dividend_windows);
    if let Some(ref w) = w_m1 {
        if !w.is_empty() {
            builder = builder.bars_m1(w);
        }
    }
    if let Some(ref w) = w_m5 {
        if !w.is_empty() {
            builder = builder.bars_m5(w);
        }
    }
    if let Some(ref w) = w_m15 {
        if !w.is_empty() {
            builder = builder.bars_m15(w);
        }
    }
    if let Some(ref w) = w_h1 {
        if !w.is_empty() {
            builder = builder.bars_h1(w);
        }
    }
    if let Some(ref w) = w_h4 {
        if !w.is_empty() {
            builder = builder.bars_h4(w);
        }
    }
    if let Some(ref w) = w_d1 {
        if !w.is_empty() {
            builder = builder.bars_d1(w);
        }
    }
    if let Some(ref w) = w_fund {
        if !w.is_empty() {
            builder = builder.funding(w);
        }
    }
    if let Some(ref w) = w_basis {
        if !w.is_empty() {
            builder = builder.basis(w);
        }
    }
    if let Some(ref w) = w_xasset {
        if !w.is_empty() {
            builder = builder.cross_asset(w);
        }
    }
    if let Some(ref w) = w_bench_d1 {
        if !w.is_empty() {
            builder = builder.benchmark_d1(w);
        }
    }
    if let Some(ref w) = w_bench_h1 {
        if !w.is_empty() {
            builder = builder.benchmark_h1(w);
        }
    }
    if let Some(ref w) = w_qqq_d1 {
        if !w.is_empty() {
            builder = builder.qqq_d1(w);
        }
    }
    if let Some(ref w) = w_btc_d1 {
        if !w.is_empty() {
            builder = builder.btc_d1(w);
        }
    }

    let frame = builder.build()?;
    Ok(evaluate_all_200_into(&frame, &mut state.scratch)?)
}

fn strip_rule_filters(bundle: &SignalBundle) -> Result<SignalBundle, TradFi200Error> {
    let pass_rules: Vec<RuleOutput> = bundle
        .rule_outputs()
        .iter()
        .map(|r| RuleOutput::pass(r.id()))
        .collect();
    SignalBundle::new(
        bundle.decision_ts(),
        bundle.bar_close_time(),
        bundle.interval(),
        bundle.session(),
        bundle.funding_cadence(),
        bundle.regime_metrics(),
        bundle.alpha_votes().to_vec(),
        pass_rules,
    )
    .map_err(|_| TradFi200Error::InvalidConfig("failed to strip rule filters for ablation"))
}

/// Raw equal-weight 184-vote baseline with zero conflict floor and zero deadband
/// (used strictly for the mandatory Conflict/Deadband On vs Off ablation).
fn naive_equal_vote_decision(
    symbol: &Symbol,
    bundle: &SignalBundle,
    verdict: &RegimeVerdict,
    config: &parangsae_strategies::AggregationConfig,
) -> Result<StrategyDecision, TradFi200Error> {
    let decision_key = compute_decision_key(
        ENGINE_VERSION,
        symbol.as_str(),
        bundle.decision_ts(),
        bundle.bar_close_time(),
        config.config_id(),
    );
    let mut sum: i128 = 0;
    let mut active: u16 = 0;
    let mut abstain: u16 = 0;
    for v in bundle.alpha_votes() {
        match v.value() {
            VoteValue::Vote(score) => {
                sum = sum
                    .checked_add(i128::from(score))
                    .ok_or(TradFi200Error::ArithmeticOverflow)?;
                active = active.saturating_add(1);
            }
            VoteValue::Abstain(_) => {
                abstain = abstain.saturating_add(1);
            }
        }
    }
    let target = if active == 0 {
        0
    } else {
        i64::try_from((sum / i128::from(active)).clamp(
            -i128::from(SIGNAL_SCORE_SCALE),
            i128::from(SIGNAL_SCORE_SCALE),
        ))
        .map_err(|_| TradFi200Error::ArithmeticOverflow)?
    };
    let target = if verdict.regime() == parangsae_core::MarketRegime::SessionClosed {
        0
    } else {
        target
    };
    let attr = DecisionAttribution {
        family_scores: [None; 7],
        family_active_counts: [0; 7],
        total_active_votes: active,
        total_abstain_votes: abstain,
        active_family_count: 0,
        active_weighted_families: 0,
        agreement_bps: BPS_SCALE,
        dampen_bps: BPS_SCALE,
        vol_scale_bps: verdict.vol_scale_bps(),
        veto_signal_ids: Vec::new(),
        veto_reasons: Vec::new(),
        raw_target_ticks: target,
        candidate_target_ticks: target,
        final_target_ticks: target,
        transition: if target == 0 {
            TransitionKind::ForcedFlat
        } else {
            TransitionKind::Resize
        },
        flat_reason: (target == 0).then_some(DecisionFlatReason::ZeroSignal),
    };
    Ok(StrategyDecision::new(
        decision_key,
        bundle.decision_ts(),
        bundle.bar_close_time(),
        bundle.interval(),
        bundle.session(),
        verdict.regime(),
        target,
        true,
        attr,
    )?)
}

fn build_multi_risk_config(
    symbols: &BTreeMap<Symbol, SymbolStreamState>,
    config: &TradFi200Config,
    session_loss_bps: u16,
) -> Result<MultiSymbolRiskConfig, TradFi200Error> {
    let eq = i128::from(config.initial_equity_ticks);
    // Allow compounding up to 100x initial equity while live `max_share_bps` enforces
    // exact dynamic equity-share cluster limits (`CryptoProxy <= 25%`, etc.).
    let ceiling_notional_ticks =
        i64::try_from(eq.saturating_mul(100).min(i128::from(i64::MAX / 4)))
            .map_err(|_| TradFi200Error::ArithmeticOverflow)?;
    let ceiling_notional = Amount::from_ticks(ceiling_notional_ticks.max(1))
        .map_err(|_| TradFi200Error::ArithmeticOverflow)?;
    let max_pos = Qty::from_ticks(1_000_000 * SCALE as i64)
        .map_err(|_| TradFi200Error::ArithmeticOverflow)?;
    let min_qty = Qty::from_ticks(100_000).map_err(|_| TradFi200Error::ArithmeticOverflow)?;
    let max_qty = Qty::from_ticks(1_000_000 * SCALE as i64)
        .map_err(|_| TradFi200Error::ArithmeticOverflow)?;
    let min_notional =
        Amount::from_ticks(500_000_000).map_err(|_| TradFi200Error::ArithmeticOverflow)?;

    let mut rules = Vec::with_capacity(symbols.len());
    for (sym, state) in symbols {
        rules.push(InstrumentRiskRule::new(
            sym.clone(),
            state.spec.risk_cluster(),
            100_000, // 0.001 tick
            100_000, // 0.001 lot step
            min_qty,
            max_qty,
            min_notional,
            ceiling_notional,
            max_pos,
        )?);
    }

    let caps = &config.portfolio_caps;
    // Give the hard risk-gate circuit breaker a +500 bps mark-to-market drift buffer
    // above the exact target allocation cap (`PortfolioCapConfig`) so a 25% open
    // position appreciating +1% overnight does not spuriously latch a permanent halt.
    let hard_rail = |group: parangsae_strategies::CapGroup| -> u16 {
        caps.group_gross_cap_bps(group)
            .saturating_add(500)
            .clamp(1, BPS_SCALE)
    };
    let mut clusters = BTreeMap::new();
    clusters.insert(
        RiskCluster::CryptoProxy,
        ClusterLimit::new(
            ceiling_notional,
            hard_rail(parangsae_strategies::CapGroup::CryptoProxy),
        )?,
    );
    clusters.insert(
        RiskCluster::UsEquityBeta,
        ClusterLimit::new(
            ceiling_notional,
            hard_rail(parangsae_strategies::CapGroup::UsEquityBeta),
        )?,
    );
    clusters.insert(
        RiskCluster::PreciousMetals,
        ClusterLimit::new(
            ceiling_notional,
            hard_rail(parangsae_strategies::CapGroup::Commodities),
        )?,
    );
    clusters.insert(
        RiskCluster::Energy,
        ClusterLimit::new(
            ceiling_notional,
            hard_rail(parangsae_strategies::CapGroup::Commodities),
        )?,
    );
    clusters.insert(
        RiskCluster::BroadIndex,
        ClusterLimit::new(
            ceiling_notional,
            hard_rail(parangsae_strategies::CapGroup::BroadIndex),
        )?,
    );

    let loss_ticks = i64::try_from((eq * i128::from(session_loss_bps)) / BPS_I128)
        .map_err(|_| TradFi200Error::ArithmeticOverflow)?
        .max(1);
    let max_session_loss =
        Amount::from_ticks(loss_ticks).map_err(|_| TradFi200Error::ArithmeticOverflow)?;

    let max_mark_age_us = config.max_mark_age_us;
    Ok(MultiSymbolRiskConfig::new(
        rules,
        clusters,
        ceiling_notional,
        max_session_loss,
        60_000_000,
        max_mark_age_us,
        1_000_000,
    )?)
}

fn export_bar_feed(feed: &CausalFeed<ResampledBar>) -> Result<Vec<BarObsSnapshot>, TradFi200Error> {
    if feed.is_empty() {
        return Ok(Vec::new());
    }
    let window = feed.window_at(DecisionTime::from_micros(UtcMicros::from_micros(i64::MAX)))?;
    let mut out = Vec::with_capacity(window.len());
    for view in window.iter() {
        let bar = *view.value();
        out.push(BarObsSnapshot {
            available_ts_us: view.available_ts().micros().micros(),
            open_time_us: bar.open_time().micros(),
            interval: SnapshotBarInterval::from_core(bar.interval()),
            open_ticks: bar.open().ticks(),
            high_ticks: bar.high().ticks(),
            low_ticks: bar.low().ticks(),
            close_ticks: bar.close().ticks(),
            volume_ticks: bar.volume().ticks(),
            count: bar.count(),
            quote_volume_ticks: bar.quote_volume().map(Notional::ticks),
            taker_buy_quote_volume_ticks: bar.taker_buy_quote_volume().map(Notional::ticks),
        });
    }
    Ok(out)
}

fn bar_obs_from_snapshot(
    snap: &BarObsSnapshot,
) -> Result<Observation<ResampledBar>, TradFi200Error> {
    let parse_px = |t: i64| {
        Price::from_ticks(t)
            .map_err(|_| TradFi200Error::Io("corrupt snapshot: invalid bar price".to_owned()))
    };
    let volume = Qty::from_ticks(snap.volume_ticks)
        .map_err(|_| TradFi200Error::Io("corrupt snapshot: invalid bar volume".to_owned()))?;
    let quote_volume = snap
        .quote_volume_ticks
        .map(|t| {
            Notional::from_ticks(t).map_err(|_| {
                TradFi200Error::Io("corrupt snapshot: invalid quote_volume".to_owned())
            })
        })
        .transpose()?;
    let taker_buy_quote_volume = snap
        .taker_buy_quote_volume_ticks
        .map(|t| {
            Notional::from_ticks(t).map_err(|_| {
                TradFi200Error::Io("corrupt snapshot: invalid taker_buy_quote_volume".to_owned())
            })
        })
        .transpose()?;
    let bar = ResampledBar::new_with_flow(
        UtcMicros::from_micros(snap.open_time_us),
        snap.interval.to_core(),
        parse_px(snap.open_ticks)?,
        parse_px(snap.high_ticks)?,
        parse_px(snap.low_ticks)?,
        parse_px(snap.close_ticks)?,
        volume,
        snap.count,
        quote_volume,
        taker_buy_quote_volume,
    )
    .map_err(|err| TradFi200Error::Io(format!("corrupt snapshot bar: {err:?}")))?;
    let close_ts = bar.close_time();
    let avail_ts = UtcMicros::from_micros(snap.available_ts_us);
    Ok(Observation::new(
        Timestamps {
            event_ts: EventTs::from_micros(close_ts),
            available_ts: AvailableTs::from_micros(avail_ts),
            received_ts: ReceivedTs::from_micros(avail_ts),
        },
        bar,
    ))
}

fn funding_obs_to_snapshot(obs: &Observation<FundingRow>) -> FundingObsSnapshot {
    let row = *obs.value();
    FundingObsSnapshot {
        available_ts_us: obs.timestamps().available_ts.micros().micros(),
        funding_time_us: row.funding_time().micros(),
        rate_ticks: row.rate().ticks(),
        interval_hours: row.interval_hours(),
    }
}

fn export_funding_feed(
    feed: &CausalFeed<FundingRow>,
) -> Result<Vec<FundingObsSnapshot>, TradFi200Error> {
    if feed.is_empty() {
        return Ok(Vec::new());
    }
    let window = feed.window_at(DecisionTime::from_micros(UtcMicros::from_micros(i64::MAX)))?;
    let mut out = Vec::with_capacity(window.len());
    for view in window.iter() {
        let row = *view.value();
        out.push(FundingObsSnapshot {
            available_ts_us: view.available_ts().micros().micros(),
            funding_time_us: row.funding_time().micros(),
            rate_ticks: row.rate().ticks(),
            interval_hours: row.interval_hours(),
        });
    }
    Ok(out)
}

fn funding_obs_from_snapshot(
    snap: &FundingObsSnapshot,
) -> Result<Observation<FundingRow>, TradFi200Error> {
    let funding_ts = UtcMicros::from_micros(snap.funding_time_us);
    let avail_ts = UtcMicros::from_micros(snap.available_ts_us);
    let row = FundingRow::new(
        funding_ts,
        Ratio::from_ticks(snap.rate_ticks),
        snap.interval_hours,
    );
    Ok(Observation::new(
        Timestamps {
            event_ts: EventTs::from_micros(funding_ts),
            available_ts: AvailableTs::from_micros(avail_ts),
            received_ts: ReceivedTs::from_micros(avail_ts),
        },
        row,
    ))
}

fn export_basis_feed(feed: &CausalFeed<BasisRow>) -> Result<Vec<BasisObsSnapshot>, TradFi200Error> {
    if feed.is_empty() {
        return Ok(Vec::new());
    }
    let window = feed.window_at(DecisionTime::from_micros(UtcMicros::from_micros(i64::MAX)))?;
    let mut out = Vec::with_capacity(window.len());
    for view in window.iter() {
        let row = *view.value();
        out.push(BasisObsSnapshot {
            available_ts_us: view.available_ts().micros().micros(),
            timestamp_us: row.timestamp.micros(),
            mark_price_ticks: row.mark_price.ticks(),
            index_price_ticks: row.index_price.ticks(),
            last_price_ticks: row.last_price.ticks(),
            spot_price_ticks: row.spot_price.map(Price::ticks),
        });
    }
    Ok(out)
}

fn basis_obs_from_snapshot(
    snap: &BasisObsSnapshot,
) -> Result<Observation<BasisRow>, TradFi200Error> {
    let parse_px = |t: i64| {
        Price::from_ticks(t)
            .map_err(|_| TradFi200Error::Io("corrupt snapshot: invalid basis price".to_owned()))
    };
    let spot = snap.spot_price_ticks.map(parse_px).transpose()?;
    let ts = UtcMicros::from_micros(snap.timestamp_us);
    let avail = UtcMicros::from_micros(snap.available_ts_us);
    let row = BasisRow::new(
        ts,
        parse_px(snap.mark_price_ticks)?,
        parse_px(snap.index_price_ticks)?,
        parse_px(snap.last_price_ticks)?,
        spot,
    );
    Ok(Observation::new(
        Timestamps {
            event_ts: EventTs::from_micros(ts),
            available_ts: AvailableTs::from_micros(avail),
            received_ts: ReceivedTs::from_micros(avail),
        },
        row,
    ))
}

fn export_xasset_feed(
    feed: &CausalFeed<CrossAssetSnapshot>,
) -> Result<Vec<CrossAssetObsSnapshot>, TradFi200Error> {
    if feed.is_empty() {
        return Ok(Vec::new());
    }
    let window = feed.window_at(DecisionTime::from_micros(UtcMicros::from_micros(i64::MAX)))?;
    let mut out = Vec::with_capacity(window.len());
    for view in window.iter() {
        let row = *view.value();
        out.push(CrossAssetObsSnapshot {
            available_ts_us: view.available_ts().micros().micros(),
            beta_resid_bench_ticks: row.beta_resid_bench_ticks,
            beta_resid_qqq_ticks: row.beta_resid_qqq_ticks,
            beta_resid_bench_h1_21_ticks: row.beta_resid_bench_h1_21_ticks,
            beta_resid_btc_5d_ticks: row.beta_resid_btc_5d_ticks,
            pair_spread_z_ticks: row.pair_spread_z_ticks,
            xsec_rank_ticks: row.xsec_rank_ticks,
            cluster_breadth: row.cluster_breadth,
            cluster_dispersion_ratio_bps: row.cluster_dispersion_ratio_bps,
            crypto_proxy_active_share_bps: row.crypto_proxy_active_share_bps,
        });
    }
    Ok(out)
}

fn xasset_obs_from_snapshot(snap: &CrossAssetObsSnapshot) -> Observation<CrossAssetSnapshot> {
    let avail = UtcMicros::from_micros(snap.available_ts_us);
    let row = CrossAssetSnapshot {
        beta_resid_bench_ticks: snap.beta_resid_bench_ticks,
        beta_resid_qqq_ticks: snap.beta_resid_qqq_ticks,
        beta_resid_bench_h1_21_ticks: snap.beta_resid_bench_h1_21_ticks,
        beta_resid_btc_5d_ticks: snap.beta_resid_btc_5d_ticks,
        pair_spread_z_ticks: snap.pair_spread_z_ticks,
        xsec_rank_ticks: snap.xsec_rank_ticks,
        cluster_breadth: snap.cluster_breadth,
        cluster_dispersion_ratio_bps: snap.cluster_dispersion_ratio_bps,
        crypto_proxy_active_share_bps: snap.crypto_proxy_active_share_bps,
    };
    Observation::new(
        Timestamps {
            event_ts: EventTs::from_micros(avail),
            available_ts: AvailableTs::from_micros(avail),
            received_ts: ReceivedTs::from_micros(avail),
        },
        row,
    )
}

fn build_causal_marks<'a>(
    obs: &'a BTreeMap<Symbol, Observation<Price>>,
    decision: DecisionTime,
) -> BTreeMap<Symbol, parangsae_core::Causal<'a, Price>> {
    let mut out = BTreeMap::new();
    for (sym, item) in obs {
        if let Some(causal) = item.causal_at(decision) {
            out.insert(sym.clone(), causal);
        }
    }
    out
}

fn desired_position_ticks(
    equity_ticks: i64,
    target_ticks: i64,
    price: Price,
    step_size_ticks: i64,
) -> Result<i64, TradFi200Error> {
    if target_ticks == 0 || equity_ticks <= 0 || price.ticks() <= 0 || step_size_ticks <= 0 {
        return Ok(0);
    }
    // target_notional = equity * target / SCALE
    let target_notional = (i128::from(equity_ticks)
        .checked_mul(i128::from(target_ticks))
        .ok_or(TradFi200Error::ArithmeticOverflow)?)
        / SCALE;
    // raw_qty = target_notional * SCALE / price
    let raw_qty = target_notional
        .checked_mul(SCALE)
        .ok_or(TradFi200Error::ArithmeticOverflow)?
        / i128::from(price.ticks());
    let step = i128::from(step_size_ticks);
    let stepped = (raw_qty / step) * step;
    i64::try_from(stepped).map_err(|_| TradFi200Error::ArithmeticOverflow)
}

fn notional_ticks(abs_qty_ticks: i64, price: Price) -> Result<i64, TradFi200Error> {
    let prod = i128::from(abs_qty_ticks)
        .checked_mul(i128::from(price.ticks()))
        .ok_or(TradFi200Error::ArithmeticOverflow)?;
    let rounded = round_against_trader(prod, SCALE, true)?;
    i64::try_from(rounded).map_err(|_| TradFi200Error::ArithmeticOverflow)
}

fn bps_cost_ceil(notional_ticks: i64, bps: u32) -> Result<i64, TradFi200Error> {
    if bps == 0 || notional_ticks == 0 {
        return Ok(0);
    }
    let prod = i128::from(notional_ticks)
        .checked_mul(i128::from(bps))
        .ok_or(TradFi200Error::ArithmeticOverflow)?;
    let ceil = round_against_trader(prod, BPS_I128, true)?;
    i64::try_from(ceil).map_err(|_| TradFi200Error::ArithmeticOverflow)
}

fn apply_slippage_price(
    price: Price,
    side: Side,
    slippage_bps: u32,
) -> Result<Price, TradFi200Error> {
    if slippage_bps == 0 {
        return Ok(price);
    }
    let delta = bps_cost_ceil(price.ticks(), slippage_bps)?;
    let adjusted = match side {
        Side::Buy => price
            .ticks()
            .checked_add(delta)
            .ok_or(TradFi200Error::ArithmeticOverflow)?,
        Side::Sell => price
            .ticks()
            .checked_sub(delta)
            .ok_or(TradFi200Error::ArithmeticOverflow)?
            .max(1),
    };
    Price::from_ticks(adjusted).map_err(|_| TradFi200Error::ArithmeticOverflow)
}

fn equity_from_parts(
    cash_ticks: i64,
    positions: &BTreeMap<Symbol, i64>,
    marks: &BTreeMap<Symbol, Price>,
) -> Result<i64, TradFi200Error> {
    let mut total = i128::from(cash_ticks);
    for (sym, &pos) in positions {
        if pos == 0 {
            continue;
        }
        let Some(&mark) = marks.get(sym) else {
            continue;
        };
        let mtm = (i128::from(pos)
            .checked_mul(i128::from(mark.ticks()))
            .ok_or(TradFi200Error::ArithmeticOverflow)?)
            / SCALE;
        total = total
            .checked_add(mtm)
            .ok_or(TradFi200Error::ArithmeticOverflow)?;
    }
    i64::try_from(total).map_err(|_| TradFi200Error::ArithmeticOverflow)
}
