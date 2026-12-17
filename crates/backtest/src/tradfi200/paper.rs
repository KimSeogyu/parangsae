//! Operational paper-mode session for the 200-signal TradFi engine backed by [`AsyncWalSink`].
//!
//! Uses a single-open dedicated writer thread for both durable decision WAL and telemetry
//! JSONL (zero per-tick `OpenOptions::open`), restores committed `decision_key`s on restart
//! so replayed bars never produce duplicate orders, and exposes zero live-order routes.

use std::fs::{self, File};
use std::io::Write;
use std::path::{Path, PathBuf};

use parangsae_core::{DecisionTime, Observation, ResampledBar, Symbol, UtcMicros};
use parangsae_risk::{HaltCause, HaltEpoch};
use parangsae_signals::{BasisRow, CrossAssetSnapshot, FundingRow};
use serde::{Deserialize, Serialize};

use crate::tradfi200::async_wal::{AsyncWalConfig, AsyncWalSink, AsyncWalStats};
use crate::tradfi200::engine::{CommittedDecision, TradFi200Engine, TradFi200EngineSnapshot};
use crate::tradfi200::types::{
    OpenMarks, PortfolioStepOutcome, SymbolSpec, TradFi200Config, TradFi200Error,
    DEFAULT_LIVE_PAPER_MAX_MARK_AGE_US,
};

/// Durable WAL record persisted by [`TradFi200PaperSession`].
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub enum TradFi200WalRecord {
    Decision(CommittedDecision),
    StepSummary {
        decision_ts_us: i64,
        equity_ticks: i64,
        cash_ticks: i64,
        trades_executed: usize,
        risk_halted: bool,
    },
}

/// Configuration for [`TradFi200PaperSession`].
#[derive(Clone, Debug)]
pub struct TradFi200PaperConfig {
    pub state_dir: PathBuf,
    pub engine: TradFi200Config,
    pub session_loss_bps: u16,
    /// Maximum allowed mark age in microseconds for live paper polling.
    /// Defaults to 5 minutes (`300_000_000` us); override via [`Self::with_max_mark_age_us`]
    /// for custom or daily cadences.
    pub max_mark_age_us: u64,
    pub wal_config: AsyncWalConfig,
    pub telemetry_config: AsyncWalConfig,
}

impl TradFi200PaperConfig {
    pub fn new(state_dir: impl AsRef<Path>, engine: TradFi200Config) -> Self {
        Self {
            state_dir: state_dir.as_ref().to_path_buf(),
            engine,
            session_loss_bps: 600,
            max_mark_age_us: DEFAULT_LIVE_PAPER_MAX_MARK_AGE_US,
            wal_config: AsyncWalConfig::durable_wal(),
            telemetry_config: AsyncWalConfig::paper_default(),
        }
    }

    pub const fn with_max_mark_age_us(mut self, max_mark_age_us: u64) -> Self {
        self.max_mark_age_us = max_mark_age_us;
        self
    }

    pub const fn with_session_loss_bps(mut self, session_loss_bps: u16) -> Self {
        self.session_loss_bps = session_loss_bps;
        self
    }
}

/// Paper-only operational session wrapping [`TradFi200Engine`], atomic state snapshots,
/// and lock-free [`AsyncWalSink`]s.
pub struct TradFi200PaperSession {
    engine: TradFi200Engine,
    wal_path: PathBuf,
    telemetry_path: PathBuf,
    snapshot_path: PathBuf,
    wal_sink: AsyncWalSink,
    telemetry_sink: AsyncWalSink,
}

impl TradFi200PaperSession {
    /// Start or recover a paper session in `cfg.state_dir`.
    ///
    /// Restores full durable engine state from `state.snapshot.json` (cash, positions,
    /// pending targets, marks, funding cursors, `CausalFeed` warmups, `RthRegimeClassifier`
    /// anchors, and `MultiSymbolRiskGate` state/halt latches) if present, then replays any
    /// `decisions.wal` tail records beyond the snapshot so crash/restart is bit-exact and
    /// replayed bars are deduplicated idempotently.
    pub fn open_or_recover(
        specs: Vec<SymbolSpec>,
        cfg: TradFi200PaperConfig,
    ) -> Result<Self, TradFi200Error> {
        fs::create_dir_all(&cfg.state_dir)
            .map_err(|err| TradFi200Error::Io(format!("create state dir: {err}")))?;
        let wal_path = cfg.state_dir.join("decisions.wal");
        let telemetry_path = cfg.state_dir.join("telemetry.jsonl");
        let snapshot_path = cfg.state_dir.join("state.snapshot.json");
        let tmp_snapshot_path = snapshot_tmp_path(&snapshot_path);
        if tmp_snapshot_path.exists() {
            let _ = fs::remove_file(&tmp_snapshot_path);
        }

        let engine_cfg = cfg.engine.with_max_mark_age_us(cfg.max_mark_age_us);
        let mut engine = TradFi200Engine::with_options(
            specs,
            engine_cfg,
            false, // paper session runs on live timestamps
            cfg.session_loss_bps,
        )?;

        if snapshot_path.exists() {
            let text = fs::read_to_string(&snapshot_path)
                .map_err(|err| TradFi200Error::Io(format!("read snapshot: {err}")))?;
            let snapshot: TradFi200EngineSnapshot = serde_json::from_str(&text)
                .map_err(|err| TradFi200Error::Io(format!("corrupt snapshot: {err}")))?;
            engine.restore_snapshot(snapshot)?;
        }

        if wal_path.exists() {
            let text = fs::read_to_string(&wal_path)
                .map_err(|err| TradFi200Error::Io(format!("read wal: {err}")))?;
            let mut tail = Vec::new();
            for (idx, line) in text.lines().enumerate() {
                if line.trim().is_empty() {
                    continue;
                }
                let rec: TradFi200WalRecord = serde_json::from_str(line).map_err(|err| {
                    TradFi200Error::Io(format!("corrupt wal line {}: {err}", idx + 1))
                })?;
                if let TradFi200WalRecord::Decision(committed) = rec {
                    if !engine
                        .committed_decisions()
                        .contains_key(&committed.decision_key)
                    {
                        tail.push(committed);
                    }
                }
            }
            if !tail.is_empty() {
                engine.restore_committed(tail)?;
            }
        }

        let wal_sink = AsyncWalSink::open(&wal_path, cfg.wal_config)?;
        let telemetry_sink = AsyncWalSink::open(&telemetry_path, cfg.telemetry_config)?;

        Ok(Self {
            engine,
            wal_path,
            telemetry_path,
            snapshot_path,
            wal_sink,
            telemetry_sink,
        })
    }

    pub fn engine(&self) -> &TradFi200Engine {
        &self.engine
    }

    pub fn engine_mut(&mut self) -> &mut TradFi200Engine {
        &mut self.engine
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

    /// Atomically persist the full engine state to `state.snapshot.json`
    /// (`write -> sync_all -> rename -> sync parent dir`).
    pub fn save_snapshot(&self) -> Result<(), TradFi200Error> {
        let snapshot = self.engine.export_snapshot()?;
        write_atomic_snapshot(&self.snapshot_path, &snapshot)
    }

    /// Monotonically latch a sticky risk halt and immediately persist it to disk.
    pub fn latch_risk_halt(&mut self, cause: HaltCause) -> Result<HaltEpoch, TradFi200Error> {
        let epoch = self.engine.latch_risk_halt(cause);
        self.save_snapshot()?;
        Ok(epoch)
    }

    pub fn push_bar(
        &mut self,
        symbol: &Symbol,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        self.engine.push_bar_idempotent(symbol, obs)
    }

    pub fn push_funding(
        &mut self,
        symbol: &Symbol,
        obs: Observation<FundingRow>,
    ) -> Result<(), TradFi200Error> {
        self.engine.push_funding_idempotent(symbol, obs)
    }

    pub fn push_basis(
        &mut self,
        symbol: &Symbol,
        obs: Observation<BasisRow>,
    ) -> Result<(), TradFi200Error> {
        self.engine.push_basis_idempotent(symbol, obs)
    }

    pub fn push_cross_asset(
        &mut self,
        symbol: &Symbol,
        obs: Observation<CrossAssetSnapshot>,
    ) -> Result<(), TradFi200Error> {
        self.engine.push_cross_asset_idempotent(symbol, obs)
    }

    pub fn push_benchmark_d1(
        &mut self,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        self.engine.push_benchmark_d1_idempotent(obs)
    }

    pub fn push_benchmark_h1(
        &mut self,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        self.engine.push_benchmark_h1_idempotent(obs)
    }

    pub fn push_qqq_d1(&mut self, obs: Observation<ResampledBar>) -> Result<(), TradFi200Error> {
        self.engine.push_qqq_d1_idempotent(obs)
    }

    pub fn push_btc_d1(&mut self, obs: Observation<ResampledBar>) -> Result<(), TradFi200Error> {
        self.engine.push_btc_d1_idempotent(obs)
    }

    /// Evaluate one portfolio step, atomically persist the updated engine snapshot,
    /// flush durable WAL records, and emit telemetry via [`AsyncWalSink`].
    pub fn on_bar_step(
        &mut self,
        decision: DecisionTime,
        active_symbols: &[Symbol],
        opens_for_pending: Option<(UtcMicros, &OpenMarks)>,
    ) -> Result<PortfolioStepOutcome, TradFi200Error> {
        let prev_gate_version = self.engine.risk_gate().snapshot().version;
        let prev_halted = self.engine.risk_gate().is_halted();

        let outcome =
            self.engine
                .evaluate_portfolio(decision, active_symbols, opens_for_pending)?;

        let mut new_decisions = Vec::new();
        for step in outcome.decisions.values() {
            if step.duplicate_suppressed {
                continue;
            }
            if let Some(committed) = self
                .engine
                .committed_decisions()
                .get(&step.decision.decision_key())
            {
                new_decisions.push(committed.clone());
            }
        }

        // Persist the complete atomic snapshot BEFORE flushing WAL lines so a crash
        // between snapshot rename and WAL flush never leaves snapshot T-1 paired with
        // WAL decision T (which would suppress T's pending_target on replay).
        let state_changed = !new_decisions.is_empty()
            || !outcome.executed_trades.is_empty()
            || outcome.funding_pnl_ticks != 0
            || self.engine.risk_gate().snapshot().version != prev_gate_version
            || self.engine.risk_gate().is_halted() != prev_halted;
        if state_changed {
            self.save_snapshot()?;
        }

        if !new_decisions.is_empty() {
            for committed in new_decisions {
                let line = serde_json::to_string(&TradFi200WalRecord::Decision(committed))
                    .map_err(|err| TradFi200Error::Io(err.to_string()))?;
                self.wal_sink.write_line(&line)?;
            }
            self.wal_sink.flush()?;
        }

        let summary_rec = TradFi200WalRecord::StepSummary {
            decision_ts_us: decision.micros().micros(),
            equity_ticks: outcome.equity_ticks,
            cash_ticks: outcome.cash_ticks,
            trades_executed: outcome.executed_trades.len(),
            risk_halted: outcome.risk_halted,
        };
        let tele_line = serde_json::to_string(&summary_rec)
            .map_err(|err| TradFi200Error::Io(err.to_string()))?;
        let _ = self.telemetry_sink.try_write_line(&tele_line)?;

        Ok(outcome)
    }

    pub fn flush(&self) -> Result<(), TradFi200Error> {
        self.save_snapshot()?;
        self.wal_sink.flush()?;
        self.telemetry_sink.flush()?;
        Ok(())
    }

    pub fn shutdown(self) -> Result<(AsyncWalStats, AsyncWalStats), TradFi200Error> {
        self.save_snapshot()?;
        let wal_stats = self.wal_sink.shutdown()?;
        let tele_stats = self.telemetry_sink.shutdown()?;
        Ok((wal_stats, tele_stats))
    }
}

fn snapshot_tmp_path(snapshot_path: &Path) -> PathBuf {
    let mut os = snapshot_path.as_os_str().to_os_string();
    os.push(".tmp");
    PathBuf::from(os)
}

fn write_atomic_snapshot(
    snapshot_path: &Path,
    snapshot: &TradFi200EngineSnapshot,
) -> Result<(), TradFi200Error> {
    let payload = serde_json::to_vec(snapshot)
        .map_err(|err| TradFi200Error::Io(format!("serialize snapshot: {err}")))?;
    let tmp_path = snapshot_tmp_path(snapshot_path);
    {
        let mut file = File::create(&tmp_path).map_err(|err| {
            TradFi200Error::Io(format!("create tmp snapshot {}: {err}", tmp_path.display()))
        })?;
        file.write_all(&payload).map_err(|err| {
            TradFi200Error::Io(format!("write tmp snapshot {}: {err}", tmp_path.display()))
        })?;
        file.sync_all().map_err(|err| {
            TradFi200Error::Io(format!("sync tmp snapshot {}: {err}", tmp_path.display()))
        })?;
    }
    fs::rename(&tmp_path, snapshot_path).map_err(|err| {
        TradFi200Error::Io(format!(
            "rename snapshot {} -> {}: {err}",
            tmp_path.display(),
            snapshot_path.display()
        ))
    })?;
    if let Some(parent) = snapshot_path.parent() {
        if let Ok(dir) = File::open(parent) {
            let _ = dir.sync_all();
        }
    }
    Ok(())
}
