//! Cross-sectional USD-M funding spread long/short paper trading engine (`H06`).
//!
//! Ranks a symbol universe by trailing cumulative settled funding (default 72h),
//! shorts the top `top_k` highest-funding contracts, longs the bottom `top_k`
//! lowest-funding contracts with equal dollar-neutral weights (`sum == 0`),
//! settles causal funding cashflows idempotently across restarts, and enforces
//! a peak-to-trough drawdown halt. Pure checked `i128` fixed-point (`10^8` ticks);
//! zero floating-point arithmetic, zero live order routes.

use std::collections::{BTreeMap, BTreeSet};
use std::fmt;
use std::fs::{self, File};
use std::io::Write;
use std::path::{Path, PathBuf};

use parangsae_core::{Symbol, BPS_SCALE, SCALE};
use serde::{Deserialize, Serialize};

use crate::tradfi200::async_wal::{AsyncWalConfig, AsyncWalError, AsyncWalSink, AsyncWalStats};
use crate::FundingStamp;

const HOUR_US: i64 = 3_600_000_000;
const RETENTION_MS: i64 = 30 * 86_400_000;
const REBALANCE_DRIFT_DEADBAND_BPS: i128 = 200;
const TELEMETRY_MAX_BYTES: u64 = 16 * 1024 * 1024;
const TELEMETRY_MAX_ROTATED_FILES: usize = 3;

/// Returns the bounded rotating telemetry configuration (`16 MiB x 3`).
pub const fn default_telemetry_wal_config() -> AsyncWalConfig {
    AsyncWalConfig::paper_default().with_rotation(TELEMETRY_MAX_BYTES, TELEMETRY_MAX_ROTATED_FILES)
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum XsecFundingError {
    InvalidConfig(String),
    MissingQuote(Symbol),
    Overflow,
    Io(String),
}

impl fmt::Display for XsecFundingError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::InvalidConfig(msg) => write!(f, "invalid xsec_funding config: {msg}"),
            Self::MissingQuote(sym) => write!(f, "missing live quote for {sym}"),
            Self::Overflow => write!(f, "fixed-point arithmetic overflow"),
            Self::Io(msg) => write!(f, "xsec_funding io error: {msg}"),
        }
    }
}

impl std::error::Error for XsecFundingError {}

impl From<AsyncWalError> for XsecFundingError {
    fn from(err: AsyncWalError) -> Self {
        Self::Io(err.to_string())
    }
}

/// Strategy and risk configuration for [`XsecFundingSession`].
///
/// Deliberately does not implement `Default`; callers must specify every parameter explicitly.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct XsecFundingConfig {
    pub symbols: Vec<Symbol>,
    pub initial_usdt_ticks: i64,
    pub top_k: usize,
    pub leg_weight_bps: i64,
    pub rebalance_hours: u64,
    pub funding_window_hours: u64,
    pub fee_bps: i64,
    pub slippage_bps: i64,
    pub max_drawdown_bps: u32,
}

impl XsecFundingConfig {
    pub fn validate(&self) -> Result<(), XsecFundingError> {
        if self.symbols.is_empty() {
            return Err(XsecFundingError::InvalidConfig(
                "symbols must not be empty".to_owned(),
            ));
        }
        let mut seen = BTreeSet::new();
        for sym in &self.symbols {
            if !seen.insert(sym.clone()) {
                return Err(XsecFundingError::InvalidConfig(format!(
                    "duplicate symbol: {sym}"
                )));
            }
        }
        if self.initial_usdt_ticks <= 0 {
            return Err(XsecFundingError::InvalidConfig(
                "initial_usdt_ticks must be > 0".to_owned(),
            ));
        }
        if self.top_k < 1 {
            return Err(XsecFundingError::InvalidConfig(
                "top_k must be >= 1".to_owned(),
            ));
        }
        let two_k = self
            .top_k
            .checked_mul(2)
            .ok_or_else(|| XsecFundingError::InvalidConfig("top_k overflow".to_owned()))?;
        if two_k > self.symbols.len() {
            return Err(XsecFundingError::InvalidConfig(format!(
                "2 * top_k ({two_k}) exceeds symbols.len() ({})",
                self.symbols.len()
            )));
        }
        let bps_max = i64::from(BPS_SCALE);
        if self.leg_weight_bps <= 0 || self.leg_weight_bps > bps_max {
            return Err(XsecFundingError::InvalidConfig(
                "leg_weight_bps must be in 1..=10000".to_owned(),
            ));
        }
        if self.rebalance_hours == 0 {
            return Err(XsecFundingError::InvalidConfig(
                "rebalance_hours must be >= 1".to_owned(),
            ));
        }
        if self.funding_window_hours == 0 {
            return Err(XsecFundingError::InvalidConfig(
                "funding_window_hours must be >= 1".to_owned(),
            ));
        }
        if self.fee_bps < 0 || self.fee_bps > bps_max {
            return Err(XsecFundingError::InvalidConfig(
                "fee_bps must be in 0..=10000".to_owned(),
            ));
        }
        if self.slippage_bps < 0 || self.slippage_bps > bps_max {
            return Err(XsecFundingError::InvalidConfig(
                "slippage_bps must be in 0..=10000".to_owned(),
            ));
        }
        if self.max_drawdown_bps == 0 || self.max_drawdown_bps > u32::from(BPS_SCALE) {
            return Err(XsecFundingError::InvalidConfig(
                "max_drawdown_bps must be in 1..=10000".to_owned(),
            ));
        }
        Ok(())
    }
}

/// Live top-of-book and mark quote for one perpetual symbol in `10^8` fixed-point ticks.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct LivePerpQuote {
    pub bid_ticks: i64,
    pub ask_ticks: i64,
    pub mark_ticks: i64,
}

impl LivePerpQuote {
    pub fn new(bid_ticks: i64, ask_ticks: i64, mark_ticks: i64) -> Result<Self, XsecFundingError> {
        if bid_ticks <= 0 || ask_ticks <= 0 || mark_ticks <= 0 {
            return Err(XsecFundingError::InvalidConfig(
                "quote prices must be > 0".to_owned(),
            ));
        }
        if bid_ticks > ask_ticks {
            return Err(XsecFundingError::InvalidConfig(format!(
                "crossed quote bid={bid_ticks} > ask={ask_ticks}"
            )));
        }
        Ok(Self {
            bid_ticks,
            ask_ticks,
            mark_ticks,
        })
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct FundingRecord {
    pub funding_time_ms: i64,
    pub available_us: i64,
    pub rate_ticks: i64,
    pub interval_hours: i64,
}

impl FundingRecord {
    fn from_stamp(stamp: &FundingStamp) -> Self {
        Self {
            funding_time_ms: stamp.funding_time.micros().div_euclid(1_000),
            available_us: stamp.available.micros(),
            rate_ticks: stamp.rate.ticks(),
            interval_hours: stamp.interval_hours,
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct XsecExecutedTrade {
    pub symbol: String,
    pub ts_us: i64,
    pub delta_qty_ticks: i64,
    pub fill_price_ticks: i64,
    pub notional_ticks: i64,
    pub fee_ticks: i64,
    pub slippage_ticks: i64,
    pub new_position_ticks: i64,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct XsecFundingSettled {
    pub symbol: String,
    pub funding_time_ms: i64,
    pub rate_ticks: i64,
    pub mark_ticks: i64,
    pub position_ticks: i64,
    pub funding_pnl_ticks: i64,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct XsecTickOutcome {
    pub ts_us: i64,
    pub equity_ticks: i64,
    pub cash_ticks: i64,
    pub peak_equity_ticks: i64,
    pub funding_pnl_ticks: i64,
    pub rebalanced: bool,
    pub risk_halted: bool,
    pub halt_cause: Option<String>,
    pub executed_trades: Vec<XsecExecutedTrade>,
    pub settled_funding: Vec<XsecFundingSettled>,
    pub trailing_funding_ticks: BTreeMap<String, i64>,
    pub target_weights_bps: BTreeMap<String, i64>,
}

/// Crash-recoverable JSON snapshot of the cross-sectional funding strategy state.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct XsecFundingState {
    pub session_started_ms: i64,
    pub last_wal_seq: u64,
    pub last_rebalance_us: Option<i64>,
    pub initial_usdt_ticks: i64,
    pub cash_ticks: i64,
    pub peak_equity_ticks: i64,
    pub bars_evaluated: u64,
    pub trades_executed: u64,
    pub total_fees_ticks: i64,
    pub total_slippage_ticks: i64,
    pub total_funding_ticks: i64,
    pub risk_halted: bool,
    pub halt_cause: Option<String>,
    pub halt_epoch: u64,
    pub positions_ticks: BTreeMap<String, i64>,
    pub target_weights_bps: BTreeMap<String, i64>,
    pub trailing_funding_ticks: BTreeMap<String, i64>,
    pub last_quotes: BTreeMap<String, LivePerpQuote>,
    pub funding_history: BTreeMap<String, Vec<FundingRecord>>,
    pub applied_funding_keys: BTreeSet<(String, i64)>,
}

impl XsecFundingState {
    fn new_initial(cfg: &XsecFundingConfig, session_started_ms: i64) -> Self {
        let mut positions_ticks = BTreeMap::new();
        let mut target_weights_bps = BTreeMap::new();
        let mut trailing_funding_ticks = BTreeMap::new();
        let mut funding_history = BTreeMap::new();
        for sym in &cfg.symbols {
            let key = sym.as_str().to_owned();
            positions_ticks.insert(key.clone(), 0);
            target_weights_bps.insert(key.clone(), 0);
            trailing_funding_ticks.insert(key.clone(), 0);
            funding_history.insert(key, Vec::new());
        }
        Self {
            session_started_ms,
            last_wal_seq: 0,
            last_rebalance_us: None,
            initial_usdt_ticks: cfg.initial_usdt_ticks,
            cash_ticks: cfg.initial_usdt_ticks,
            peak_equity_ticks: cfg.initial_usdt_ticks,
            bars_evaluated: 0,
            trades_executed: 0,
            total_fees_ticks: 0,
            total_slippage_ticks: 0,
            total_funding_ticks: 0,
            risk_halted: false,
            halt_cause: None,
            halt_epoch: 0,
            positions_ticks,
            target_weights_bps,
            trailing_funding_ticks,
            last_quotes: BTreeMap::new(),
            funding_history,
            applied_funding_keys: BTreeSet::new(),
        }
    }

    /// Computes `cash_ticks + sum(position_ticks * mark_ticks / SCALE)`.
    pub fn equity_ticks(&self) -> Result<i64, XsecFundingError> {
        let mut total = i128::from(self.cash_ticks);
        for (sym, &pos) in &self.positions_ticks {
            if pos == 0 {
                continue;
            }
            let quote = self.last_quotes.get(sym).ok_or_else(|| {
                XsecFundingError::InvalidConfig(format!("missing mark quote for open {sym}"))
            })?;
            let mtm = i128::from(pos)
                .checked_mul(i128::from(quote.mark_ticks))
                .ok_or(XsecFundingError::Overflow)?
                / SCALE;
            total = total.checked_add(mtm).ok_or(XsecFundingError::Overflow)?;
        }
        i64::try_from(total).map_err(|_| XsecFundingError::Overflow)
    }
}

/// Compact event-only WAL record persisted in `decisions.wal` (no idle tick lines).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub enum XsecFundingWalRecord {
    FundingSettled {
        seq: u64,
        ts_us: i64,
        symbol: String,
        funding_time_ms: i64,
        rate_ticks: i64,
        mark_ticks: i64,
        position_ticks: i64,
        funding_pnl_ticks: i64,
        cash_ticks: i64,
        total_funding_ticks: i64,
    },
    Rebalance {
        seq: u64,
        ts_us: i64,
        trailing_funding_ticks: BTreeMap<String, i64>,
        target_weights_bps: BTreeMap<String, i64>,
        trades: Vec<XsecExecutedTrade>,
        cash_ticks: i64,
        total_fees_ticks: i64,
        total_slippage_ticks: i64,
        trades_executed: u64,
        equity_ticks: i64,
        peak_equity_ticks: i64,
    },
    RiskHalt {
        seq: u64,
        ts_us: i64,
        cause: String,
        halt_epoch: u64,
        flatten_trades: Vec<XsecExecutedTrade>,
        cash_ticks: i64,
        total_fees_ticks: i64,
        total_slippage_ticks: i64,
        trades_executed: u64,
        equity_ticks: i64,
    },
}

impl XsecFundingWalRecord {
    const fn seq(&self) -> u64 {
        match self {
            Self::FundingSettled { seq, .. }
            | Self::Rebalance { seq, .. }
            | Self::RiskHalt { seq, .. } => *seq,
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct XsecTelemetryRecord {
    ts_us: i64,
    equity_ticks: i64,
    cash_ticks: i64,
    trades_executed: u64,
    total_funding_ticks: i64,
    risk_halted: bool,
}

/// Paper-mode session managing state persistence, event WAL, rotating telemetry,
/// funding settlement, cross-sectional ranking, rebalancing, and drawdown protection.
pub struct XsecFundingSession {
    config: XsecFundingConfig,
    state: XsecFundingState,
    wal_path: PathBuf,
    telemetry_path: PathBuf,
    snapshot_path: PathBuf,
    wal_sink: AsyncWalSink,
    telemetry_sink: AsyncWalSink,
}

impl XsecFundingSession {
    /// Opens an existing session from `state_dir` or initializes a fresh one anchored at `now_us`.
    pub fn open_or_recover(
        state_dir: impl AsRef<Path>,
        config: XsecFundingConfig,
        telemetry_config: AsyncWalConfig,
        now_us: i64,
    ) -> Result<Self, XsecFundingError> {
        config.validate()?;
        let dir = state_dir.as_ref();
        fs::create_dir_all(dir)
            .map_err(|err| XsecFundingError::Io(format!("create state dir: {err}")))?;

        let wal_path = dir.join("decisions.wal");
        let telemetry_path = dir.join("telemetry.jsonl");
        let snapshot_path = dir.join("state.snapshot.json");
        let tmp_path = snapshot_tmp_path(&snapshot_path);
        if tmp_path.exists() {
            let _ = fs::remove_file(&tmp_path);
        }

        let session_started_ms = now_us.div_euclid(1_000);
        let had_snapshot = snapshot_path.exists();
        let mut state = if had_snapshot {
            let text = fs::read_to_string(&snapshot_path)
                .map_err(|err| XsecFundingError::Io(format!("read snapshot: {err}")))?;
            serde_json::from_str::<XsecFundingState>(&text)
                .map_err(|err| XsecFundingError::Io(format!("corrupt snapshot: {err}")))?
        } else {
            XsecFundingState::new_initial(&config, session_started_ms)
        };

        if wal_path.exists() {
            let text = fs::read_to_string(&wal_path)
                .map_err(|err| XsecFundingError::Io(format!("read wal: {err}")))?;
            for (idx, line) in text.lines().enumerate() {
                if line.trim().is_empty() {
                    continue;
                }
                let rec: XsecFundingWalRecord = serde_json::from_str(line).map_err(|err| {
                    XsecFundingError::Io(format!("corrupt wal line {}: {err}", idx + 1))
                })?;
                if rec.seq() > state.last_wal_seq {
                    apply_wal_record(&mut state, rec);
                }
            }
        }

        if !had_snapshot {
            write_atomic_snapshot(&snapshot_path, &state)?;
        }

        let wal_sink = AsyncWalSink::open(&wal_path, AsyncWalConfig::durable_wal())?;
        let telemetry_sink = AsyncWalSink::open(&telemetry_path, telemetry_config)?;

        Ok(Self {
            config,
            state,
            wal_path,
            telemetry_path,
            snapshot_path,
            wal_sink,
            telemetry_sink,
        })
    }

    pub fn config(&self) -> &XsecFundingConfig {
        &self.config
    }

    pub fn state(&self) -> &XsecFundingState {
        &self.state
    }

    pub fn wal_path(&self) -> &Path {
        &self.wal_path
    }

    pub fn telemetry_path(&self) -> &Path {
        &self.telemetry_path
    }

    pub fn snapshot_path(&self) -> &Path {
        &self.snapshot_path
    }

    /// Seeds pre-launch historical funding stamps into history and `applied_funding_keys`
    /// without crediting any funding PnL.
    pub fn seed_funding_history(
        &mut self,
        symbol: &Symbol,
        stamps: &[FundingStamp],
    ) -> Result<(), XsecFundingError> {
        let key = symbol.as_str().to_owned();
        if !self.state.positions_ticks.contains_key(&key) {
            return Err(XsecFundingError::InvalidConfig(format!(
                "unknown symbol in seed_funding_history: {symbol}"
            )));
        }
        let mut records: Vec<FundingRecord> =
            stamps.iter().map(FundingRecord::from_stamp).collect();
        merge_funding_records(
            self.state.funding_history.entry(key.clone()).or_default(),
            &mut records,
            self.state.session_started_ms,
        );
        for rec in self.state.funding_history.get(&key).into_iter().flatten() {
            if rec.funding_time_ms <= self.state.session_started_ms {
                self.state
                    .applied_funding_keys
                    .insert((key.clone(), rec.funding_time_ms));
            }
        }
        Ok(())
    }

    /// Latches an external halt (e.g. stale feed watchdog) and persists it immediately.
    pub fn latch_risk_halt(&mut self, cause: &str, ts_us: i64) -> Result<u64, XsecFundingError> {
        if !self.state.risk_halted {
            self.state.risk_halted = true;
            self.state.halt_cause = Some(cause.to_owned());
            self.state.halt_epoch = self.state.halt_epoch.saturating_add(1);
            let equity_ticks = self.state.equity_ticks()?;
            let seq = self.next_wal_seq();
            let wal_rec = XsecFundingWalRecord::RiskHalt {
                seq,
                ts_us,
                cause: cause.to_owned(),
                halt_epoch: self.state.halt_epoch,
                flatten_trades: Vec::new(),
                cash_ticks: self.state.cash_ticks,
                total_fees_ticks: self.state.total_fees_ticks,
                total_slippage_ticks: self.state.total_slippage_ticks,
                trades_executed: self.state.trades_executed,
                equity_ticks,
            };
            self.save_snapshot()?;
            self.emit_wal_record(&wal_rec)?;
        }
        Ok(self.state.halt_epoch)
    }

    /// Evaluates one live tick: ingests quotes & funding stamps, settles eligible funding,
    /// checks the drawdown guard (flattening if breached), and rebalances when due.
    pub fn on_tick(
        &mut self,
        now_us: i64,
        quotes: &BTreeMap<Symbol, LivePerpQuote>,
        funding_by_symbol: &BTreeMap<Symbol, Vec<FundingStamp>>,
    ) -> Result<XsecTickOutcome, XsecFundingError> {
        for sym in &self.config.symbols {
            if let Some(&q) = quotes.get(sym) {
                let _ = LivePerpQuote::new(q.bid_ticks, q.ask_ticks, q.mark_ticks)?;
                self.state.last_quotes.insert(sym.as_str().to_owned(), q);
            } else if !self.state.last_quotes.contains_key(sym.as_str()) {
                return Err(XsecFundingError::MissingQuote(sym.clone()));
            }
        }

        let now_ms = now_us.div_euclid(1_000);
        for (sym, stamps) in funding_by_symbol {
            let key = sym.as_str().to_owned();
            if !self.state.positions_ticks.contains_key(&key) {
                continue;
            }
            let mut records: Vec<FundingRecord> =
                stamps.iter().map(FundingRecord::from_stamp).collect();
            merge_funding_records(
                self.state.funding_history.entry(key).or_default(),
                &mut records,
                now_ms,
            );
        }

        let mut wal_events: Vec<XsecFundingWalRecord> = Vec::new();
        let mut settled_funding: Vec<XsecFundingSettled> = Vec::new();
        let mut step_funding_pnl: i128 = 0;

        let prune_cutoff_ms = now_ms.saturating_sub(RETENTION_MS);
        self.state
            .applied_funding_keys
            .retain(|&(_, ft_ms)| ft_ms >= prune_cutoff_ms);

        for sym_idx in 0..self.config.symbols.len() {
            let sym = self.config.symbols[sym_idx].clone();
            let sym_key = sym.as_str().to_owned();
            let pos_ticks = self
                .state
                .positions_ticks
                .get(&sym_key)
                .copied()
                .unwrap_or(0);
            let mark_ticks = self
                .state
                .last_quotes
                .get(&sym_key)
                .ok_or_else(|| XsecFundingError::MissingQuote(sym.clone()))?
                .mark_ticks;
            let history = self
                .state
                .funding_history
                .get(&sym_key)
                .cloned()
                .unwrap_or_default();

            for rec in history {
                if rec.funding_time_ms <= self.state.session_started_ms {
                    self.state
                        .applied_funding_keys
                        .insert((sym_key.clone(), rec.funding_time_ms));
                    continue;
                }
                if rec.funding_time_ms < prune_cutoff_ms || rec.available_us > now_us {
                    continue;
                }
                let dedup_key = (sym_key.clone(), rec.funding_time_ms);
                if self.state.applied_funding_keys.contains(&dedup_key) {
                    continue;
                }
                self.state.applied_funding_keys.insert(dedup_key);

                if pos_ticks == 0 {
                    continue;
                }
                let funding_pnl_ticks =
                    compute_funding_pnl_ticks(pos_ticks, mark_ticks, rec.rate_ticks)?;
                self.state.cash_ticks = self
                    .state
                    .cash_ticks
                    .checked_add(funding_pnl_ticks)
                    .ok_or(XsecFundingError::Overflow)?;
                self.state.total_funding_ticks = self
                    .state
                    .total_funding_ticks
                    .checked_add(funding_pnl_ticks)
                    .ok_or(XsecFundingError::Overflow)?;
                step_funding_pnl = step_funding_pnl
                    .checked_add(i128::from(funding_pnl_ticks))
                    .ok_or(XsecFundingError::Overflow)?;

                settled_funding.push(XsecFundingSettled {
                    symbol: sym_key.clone(),
                    funding_time_ms: rec.funding_time_ms,
                    rate_ticks: rec.rate_ticks,
                    mark_ticks,
                    position_ticks: pos_ticks,
                    funding_pnl_ticks,
                });

                let seq = self.next_wal_seq();
                wal_events.push(XsecFundingWalRecord::FundingSettled {
                    seq,
                    ts_us: now_us,
                    symbol: sym_key.clone(),
                    funding_time_ms: rec.funding_time_ms,
                    rate_ticks: rec.rate_ticks,
                    mark_ticks,
                    position_ticks: pos_ticks,
                    funding_pnl_ticks,
                    cash_ticks: self.state.cash_ticks,
                    total_funding_ticks: self.state.total_funding_ticks,
                });
            }
        }

        let trailing = self.compute_trailing_funding_map(now_us)?;
        self.state.trailing_funding_ticks = trailing.clone();

        let mut equity_ticks = self.state.equity_ticks()?;
        if equity_ticks > self.state.peak_equity_ticks {
            self.state.peak_equity_ticks = equity_ticks;
        }

        let mut executed_trades: Vec<XsecExecutedTrade> = Vec::new();
        let mut rebalanced = false;
        let mut state_changed = !settled_funding.is_empty();

        let keep_bps =
            i128::from(u32::from(BPS_SCALE).saturating_sub(self.config.max_drawdown_bps));
        let dd_threshold = i128::from(self.state.peak_equity_ticks)
            .checked_mul(keep_bps)
            .ok_or(XsecFundingError::Overflow)?
            / i128::from(BPS_SCALE);

        if !self.state.risk_halted && i128::from(equity_ticks) < dd_threshold {
            let flatten_trades = self.flatten_all_positions(now_us)?;
            executed_trades.extend(flatten_trades.iter().cloned());
            self.state.risk_halted = true;
            self.state.halt_cause = Some("MaxDrawdown".to_owned());
            self.state.halt_epoch = self.state.halt_epoch.saturating_add(1);
            for w in self.state.target_weights_bps.values_mut() {
                *w = 0;
            }
            equity_ticks = self.state.equity_ticks()?;
            let seq = self.next_wal_seq();
            wal_events.push(XsecFundingWalRecord::RiskHalt {
                seq,
                ts_us: now_us,
                cause: "MaxDrawdown".to_owned(),
                halt_epoch: self.state.halt_epoch,
                flatten_trades,
                cash_ticks: self.state.cash_ticks,
                total_fees_ticks: self.state.total_fees_ticks,
                total_slippage_ticks: self.state.total_slippage_ticks,
                trades_executed: self.state.trades_executed,
                equity_ticks,
            });
            state_changed = true;
        } else if !self.state.risk_halted && self.is_rebalance_due(now_us)? {
            let targets = compute_target_weights_bps(
                &self.config.symbols,
                &trailing,
                self.config.top_k,
                self.config.leg_weight_bps,
            );
            let reb_trades = self.execute_rebalance(now_us, equity_ticks, &targets)?;
            executed_trades.extend(reb_trades.iter().cloned());
            self.state.target_weights_bps = targets.clone();
            self.state.last_rebalance_us = Some(now_us);
            equity_ticks = self.state.equity_ticks()?;
            if equity_ticks > self.state.peak_equity_ticks {
                self.state.peak_equity_ticks = equity_ticks;
            }
            rebalanced = true;
            state_changed = true;

            let seq = self.next_wal_seq();
            wal_events.push(XsecFundingWalRecord::Rebalance {
                seq,
                ts_us: now_us,
                trailing_funding_ticks: trailing.clone(),
                target_weights_bps: targets,
                trades: reb_trades,
                cash_ticks: self.state.cash_ticks,
                total_fees_ticks: self.state.total_fees_ticks,
                total_slippage_ticks: self.state.total_slippage_ticks,
                trades_executed: self.state.trades_executed,
                equity_ticks,
                peak_equity_ticks: self.state.peak_equity_ticks,
            });
        }

        self.state.bars_evaluated = self.state.bars_evaluated.saturating_add(1);

        if state_changed {
            self.save_snapshot()?;
        }
        for rec in &wal_events {
            self.emit_wal_record(rec)?;
        }

        let tele = XsecTelemetryRecord {
            ts_us: now_us,
            equity_ticks,
            cash_ticks: self.state.cash_ticks,
            trades_executed: self.state.trades_executed,
            total_funding_ticks: self.state.total_funding_ticks,
            risk_halted: self.state.risk_halted,
        };
        let tele_line =
            serde_json::to_string(&tele).map_err(|err| XsecFundingError::Io(err.to_string()))?;
        let _ = self.telemetry_sink.try_write_line(&tele_line)?;

        let funding_pnl_i64 =
            i64::try_from(step_funding_pnl).map_err(|_| XsecFundingError::Overflow)?;

        Ok(XsecTickOutcome {
            ts_us: now_us,
            equity_ticks,
            cash_ticks: self.state.cash_ticks,
            peak_equity_ticks: self.state.peak_equity_ticks,
            funding_pnl_ticks: funding_pnl_i64,
            rebalanced,
            risk_halted: self.state.risk_halted,
            halt_cause: self.state.halt_cause.clone(),
            executed_trades,
            settled_funding,
            trailing_funding_ticks: trailing,
            target_weights_bps: self.state.target_weights_bps.clone(),
        })
    }

    pub fn save_snapshot(&self) -> Result<(), XsecFundingError> {
        write_atomic_snapshot(&self.snapshot_path, &self.state)
    }

    pub fn flush(&self) -> Result<(), XsecFundingError> {
        self.save_snapshot()?;
        self.wal_sink.flush()?;
        self.telemetry_sink.flush()?;
        Ok(())
    }

    pub fn shutdown(self) -> Result<(AsyncWalStats, AsyncWalStats), XsecFundingError> {
        self.save_snapshot()?;
        let wal_stats = self.wal_sink.shutdown()?;
        let tele_stats = self.telemetry_sink.shutdown()?;
        Ok((wal_stats, tele_stats))
    }

    fn next_wal_seq(&mut self) -> u64 {
        self.state.last_wal_seq = self.state.last_wal_seq.saturating_add(1);
        self.state.last_wal_seq
    }

    fn emit_wal_record(&self, rec: &XsecFundingWalRecord) -> Result<(), XsecFundingError> {
        let line =
            serde_json::to_string(rec).map_err(|err| XsecFundingError::Io(err.to_string()))?;
        self.wal_sink.write_line(&line)?;
        self.wal_sink.flush()?;
        Ok(())
    }

    fn is_rebalance_due(&self, now_us: i64) -> Result<bool, XsecFundingError> {
        let Some(last_us) = self.state.last_rebalance_us else {
            return Ok(true);
        };
        let hours_i64 =
            i64::try_from(self.config.rebalance_hours).map_err(|_| XsecFundingError::Overflow)?;
        let interval_us = hours_i64
            .checked_mul(HOUR_US)
            .ok_or(XsecFundingError::Overflow)?;
        let next_us = last_us
            .checked_add(interval_us)
            .ok_or(XsecFundingError::Overflow)?;
        Ok(now_us >= next_us)
    }

    fn compute_trailing_funding_map(
        &self,
        now_us: i64,
    ) -> Result<BTreeMap<String, i64>, XsecFundingError> {
        let hours_i64 = i64::try_from(self.config.funding_window_hours)
            .map_err(|_| XsecFundingError::Overflow)?;
        let window_us = hours_i64
            .checked_mul(HOUR_US)
            .ok_or(XsecFundingError::Overflow)?;
        let cutoff_us = now_us.saturating_sub(window_us);

        let mut out = BTreeMap::new();
        for sym in &self.config.symbols {
            let key = sym.as_str().to_owned();
            let mut sum = 0i128;
            if let Some(records) = self.state.funding_history.get(&key) {
                for rec in records {
                    if rec.available_us > now_us {
                        continue;
                    }
                    let Some(ft_us) = rec.funding_time_ms.checked_mul(1_000) else {
                        continue;
                    };
                    if ft_us >= cutoff_us && ft_us <= now_us {
                        sum = sum
                            .checked_add(i128::from(rec.rate_ticks))
                            .ok_or(XsecFundingError::Overflow)?;
                    }
                }
            }
            let sum_i64 = i64::try_from(sum).map_err(|_| XsecFundingError::Overflow)?;
            out.insert(key, sum_i64);
        }
        Ok(out)
    }

    fn execute_rebalance(
        &mut self,
        now_us: i64,
        equity_ticks: i64,
        targets_bps: &BTreeMap<String, i64>,
    ) -> Result<Vec<XsecExecutedTrade>, XsecFundingError> {
        if equity_ticks <= 0 {
            return Ok(Vec::new());
        }
        let mut trades = Vec::new();
        for sym_idx in 0..self.config.symbols.len() {
            let sym = self.config.symbols[sym_idx].clone();
            let key = sym.as_str().to_owned();
            let target_w = targets_bps.get(&key).copied().unwrap_or(0);
            let cur_pos = self.state.positions_ticks.get(&key).copied().unwrap_or(0);
            let quote = self
                .state
                .last_quotes
                .get(&key)
                .copied()
                .ok_or_else(|| XsecFundingError::MissingQuote(sym.clone()))?;

            let same_nonzero_sign = (cur_pos > 0 && target_w > 0) || (cur_pos < 0 && target_w < 0);
            if same_nonzero_sign {
                let cur_notional = i128::from(cur_pos)
                    .checked_mul(i128::from(quote.mark_ticks))
                    .ok_or(XsecFundingError::Overflow)?
                    / SCALE;
                let cur_weight_bps = cur_notional
                    .checked_mul(i128::from(BPS_SCALE))
                    .ok_or(XsecFundingError::Overflow)?
                    / i128::from(equity_ticks);
                let drift_bps = (i128::from(target_w) - cur_weight_bps).abs();
                if drift_bps < REBALANCE_DRIFT_DEADBAND_BPS {
                    continue;
                }
            }

            let target_qty_ticks = if target_w == 0 {
                0
            } else {
                let target_notional = i128::from(equity_ticks)
                    .checked_mul(i128::from(target_w))
                    .ok_or(XsecFundingError::Overflow)?
                    / i128::from(BPS_SCALE);
                let qty_i128 = target_notional
                    .checked_mul(SCALE)
                    .ok_or(XsecFundingError::Overflow)?
                    / i128::from(quote.mark_ticks);
                i64::try_from(qty_i128).map_err(|_| XsecFundingError::Overflow)?
            };

            let delta_qty_ticks = target_qty_ticks
                .checked_sub(cur_pos)
                .ok_or(XsecFundingError::Overflow)?;
            if delta_qty_ticks == 0 {
                continue;
            }
            let trade = self.apply_trade(&key, now_us, delta_qty_ticks, quote)?;
            trades.push(trade);
        }
        Ok(trades)
    }

    fn flatten_all_positions(
        &mut self,
        now_us: i64,
    ) -> Result<Vec<XsecExecutedTrade>, XsecFundingError> {
        let mut trades = Vec::new();
        for sym_idx in 0..self.config.symbols.len() {
            let sym = self.config.symbols[sym_idx].clone();
            let key = sym.as_str().to_owned();
            let cur_pos = self.state.positions_ticks.get(&key).copied().unwrap_or(0);
            if cur_pos == 0 {
                continue;
            }
            let quote = self
                .state
                .last_quotes
                .get(&key)
                .copied()
                .ok_or_else(|| XsecFundingError::MissingQuote(sym.clone()))?;
            let delta = cur_pos.checked_neg().ok_or(XsecFundingError::Overflow)?;
            let trade = self.apply_trade(&key, now_us, delta, quote)?;
            trades.push(trade);
        }
        Ok(trades)
    }

    fn apply_trade(
        &mut self,
        sym_key: &str,
        ts_us: i64,
        delta_qty_ticks: i64,
        quote: LivePerpQuote,
    ) -> Result<XsecExecutedTrade, XsecFundingError> {
        let fill_price_ticks = if delta_qty_ticks > 0 {
            quote.ask_ticks
        } else {
            quote.bid_ticks
        };
        let signed_notional = i128::from(delta_qty_ticks)
            .checked_mul(i128::from(fill_price_ticks))
            .ok_or(XsecFundingError::Overflow)?
            / SCALE;
        let abs_notional = signed_notional.abs();
        let bps_denom = i128::from(BPS_SCALE);
        let fee_ticks = i64::try_from(
            abs_notional
                .checked_mul(i128::from(self.config.fee_bps))
                .ok_or(XsecFundingError::Overflow)?
                / bps_denom,
        )
        .map_err(|_| XsecFundingError::Overflow)?;
        let slippage_ticks = i64::try_from(
            abs_notional
                .checked_mul(i128::from(self.config.slippage_bps))
                .ok_or(XsecFundingError::Overflow)?
                / bps_denom,
        )
        .map_err(|_| XsecFundingError::Overflow)?;
        let notional_ticks = i64::try_from(abs_notional).map_err(|_| XsecFundingError::Overflow)?;

        let cash_delta = signed_notional
            .checked_neg()
            .and_then(|v| v.checked_sub(i128::from(fee_ticks)))
            .and_then(|v| v.checked_sub(i128::from(slippage_ticks)))
            .ok_or(XsecFundingError::Overflow)?;
        let cash_delta_i64 = i64::try_from(cash_delta).map_err(|_| XsecFundingError::Overflow)?;

        let cur_pos = self
            .state
            .positions_ticks
            .get(sym_key)
            .copied()
            .unwrap_or(0);
        let new_position_ticks = cur_pos
            .checked_add(delta_qty_ticks)
            .ok_or(XsecFundingError::Overflow)?;

        self.state.cash_ticks = self
            .state
            .cash_ticks
            .checked_add(cash_delta_i64)
            .ok_or(XsecFundingError::Overflow)?;
        self.state
            .positions_ticks
            .insert(sym_key.to_owned(), new_position_ticks);
        self.state.total_fees_ticks = self
            .state
            .total_fees_ticks
            .checked_add(fee_ticks)
            .ok_or(XsecFundingError::Overflow)?;
        self.state.total_slippage_ticks = self
            .state
            .total_slippage_ticks
            .checked_add(slippage_ticks)
            .ok_or(XsecFundingError::Overflow)?;
        self.state.trades_executed = self.state.trades_executed.saturating_add(1);

        Ok(XsecExecutedTrade {
            symbol: sym_key.to_owned(),
            ts_us,
            delta_qty_ticks,
            fill_price_ticks,
            notional_ticks,
            fee_ticks,
            slippage_ticks,
            new_position_ticks,
        })
    }
}

/// Computes `-(qty_ticks * mark_ticks / SCALE) * rate_ticks / SCALE` in checked `i128`.
pub fn compute_funding_pnl_ticks(
    qty_ticks: i64,
    mark_ticks: i64,
    rate_ticks: i64,
) -> Result<i64, XsecFundingError> {
    let notional_ticks = i128::from(qty_ticks)
        .checked_mul(i128::from(mark_ticks))
        .ok_or(XsecFundingError::Overflow)?
        / SCALE;
    let neg_notional = notional_ticks
        .checked_neg()
        .ok_or(XsecFundingError::Overflow)?;
    let pnl = neg_notional
        .checked_mul(i128::from(rate_ticks))
        .ok_or(XsecFundingError::Overflow)?
        / SCALE;
    i64::try_from(pnl).map_err(|_| XsecFundingError::Overflow)
}

/// Ranks symbols deterministically by `(trailing_funding_ticks desc, symbol asc)` and assigns
/// `-leg_weight_bps` to top `top_k`, `+leg_weight_bps` to bottom `top_k`, and `0` to the rest.
pub fn compute_target_weights_bps(
    symbols: &[Symbol],
    trailing_funding_ticks: &BTreeMap<String, i64>,
    top_k: usize,
    leg_weight_bps: i64,
) -> BTreeMap<String, i64> {
    let mut ranked: Vec<(&str, i64)> = symbols
        .iter()
        .map(|s| {
            let score = trailing_funding_ticks.get(s.as_str()).copied().unwrap_or(0);
            (s.as_str(), score)
        })
        .collect();

    ranked.sort_by(|a, b| b.1.cmp(&a.1).then_with(|| a.0.cmp(b.0)));

    let n = ranked.len();
    let mut weights = BTreeMap::new();
    for (idx, &(sym, _)) in ranked.iter().enumerate() {
        let w = if idx < top_k {
            -leg_weight_bps
        } else if idx >= n.saturating_sub(top_k) {
            leg_weight_bps
        } else {
            0
        };
        weights.insert(sym.to_owned(), w);
    }
    weights
}

fn merge_funding_records(
    existing: &mut Vec<FundingRecord>,
    incoming: &mut Vec<FundingRecord>,
    anchor_ms: i64,
) {
    let mut by_ts: BTreeMap<i64, FundingRecord> = BTreeMap::new();
    for rec in existing.drain(..) {
        by_ts.insert(rec.funding_time_ms, rec);
    }
    for rec in incoming.drain(..) {
        by_ts.insert(rec.funding_time_ms, rec);
    }
    let cutoff_ms = anchor_ms.saturating_sub(RETENTION_MS);
    *existing = by_ts
        .into_values()
        .filter(|rec| rec.funding_time_ms >= cutoff_ms)
        .collect();
}

fn apply_wal_record(state: &mut XsecFundingState, rec: XsecFundingWalRecord) {
    match rec {
        XsecFundingWalRecord::FundingSettled {
            seq,
            symbol,
            funding_time_ms,
            funding_pnl_ticks,
            cash_ticks,
            total_funding_ticks,
            ..
        } => {
            state.last_wal_seq = seq;
            state.applied_funding_keys.insert((symbol, funding_time_ms));
            let _ = funding_pnl_ticks;
            state.cash_ticks = cash_ticks;
            state.total_funding_ticks = total_funding_ticks;
        }
        XsecFundingWalRecord::Rebalance {
            seq,
            ts_us,
            trailing_funding_ticks,
            target_weights_bps,
            trades,
            cash_ticks,
            total_fees_ticks,
            total_slippage_ticks,
            trades_executed,
            peak_equity_ticks,
            ..
        } => {
            state.last_wal_seq = seq;
            state.last_rebalance_us = Some(ts_us);
            state.trailing_funding_ticks = trailing_funding_ticks;
            state.target_weights_bps = target_weights_bps;
            for tr in trades {
                state
                    .positions_ticks
                    .insert(tr.symbol, tr.new_position_ticks);
            }
            state.cash_ticks = cash_ticks;
            state.total_fees_ticks = total_fees_ticks;
            state.total_slippage_ticks = total_slippage_ticks;
            state.trades_executed = trades_executed;
            state.peak_equity_ticks = state.peak_equity_ticks.max(peak_equity_ticks);
        }
        XsecFundingWalRecord::RiskHalt {
            seq,
            cause,
            halt_epoch,
            flatten_trades,
            cash_ticks,
            total_fees_ticks,
            total_slippage_ticks,
            trades_executed,
            ..
        } => {
            state.last_wal_seq = seq;
            state.risk_halted = true;
            state.halt_cause = Some(cause);
            state.halt_epoch = state.halt_epoch.max(halt_epoch);
            for tr in flatten_trades {
                state
                    .positions_ticks
                    .insert(tr.symbol, tr.new_position_ticks);
            }
            for w in state.target_weights_bps.values_mut() {
                *w = 0;
            }
            state.cash_ticks = cash_ticks;
            state.total_fees_ticks = total_fees_ticks;
            state.total_slippage_ticks = total_slippage_ticks;
            state.trades_executed = trades_executed;
        }
    }
}

fn snapshot_tmp_path(snapshot_path: &Path) -> PathBuf {
    let mut os = snapshot_path.as_os_str().to_os_string();
    os.push(".tmp");
    PathBuf::from(os)
}

fn write_atomic_snapshot(
    snapshot_path: &Path,
    state: &XsecFundingState,
) -> Result<(), XsecFundingError> {
    let payload = serde_json::to_vec(state)
        .map_err(|err| XsecFundingError::Io(format!("serialize snapshot: {err}")))?;
    let tmp_path = snapshot_tmp_path(snapshot_path);
    {
        let mut file = File::create(&tmp_path).map_err(|err| {
            XsecFundingError::Io(format!("create tmp snapshot {}: {err}", tmp_path.display()))
        })?;
        file.write_all(&payload).map_err(|err| {
            XsecFundingError::Io(format!("write tmp snapshot {}: {err}", tmp_path.display()))
        })?;
        file.sync_all().map_err(|err| {
            XsecFundingError::Io(format!("sync tmp snapshot {}: {err}", tmp_path.display()))
        })?;
    }
    fs::rename(&tmp_path, snapshot_path).map_err(|err| {
        XsecFundingError::Io(format!(
            "rename {} -> {}: {err}",
            tmp_path.display(),
            snapshot_path.display()
        ))
    })?;
    if let Some(parent) = snapshot_path.parent() {
        if !parent.as_os_str().is_empty() {
            let dir = File::open(parent).map_err(|err| {
                XsecFundingError::Io(format!("open parent {}: {err}", parent.display()))
            })?;
            let _ = dir.sync_all();
        }
    }
    Ok(())
}
