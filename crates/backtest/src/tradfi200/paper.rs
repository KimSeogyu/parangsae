//! Operational paper-mode session for the 200-signal TradFi engine backed by [`AsyncWalSink`].
//!
//! Uses a single-open dedicated writer thread for both durable decision WAL and telemetry
//! JSONL (zero per-tick `OpenOptions::open`), restores committed `decision_key`s on restart
//! so replayed bars never produce duplicate orders, and exposes zero live-order routes.

use std::fs;
use std::path::{Path, PathBuf};

use parangsae_core::{DecisionTime, Observation, ResampledBar, Symbol, UtcMicros};
use parangsae_signals::{BasisRow, CrossAssetSnapshot, FundingRow};
use serde::{Deserialize, Serialize};

use crate::tradfi200::async_wal::{AsyncWalConfig, AsyncWalSink, AsyncWalStats};
use crate::tradfi200::engine::{CommittedDecision, TradFi200Engine};
use crate::tradfi200::types::{
    OpenMarks, PortfolioStepOutcome, SymbolSpec, TradFi200Config, TradFi200Error,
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
    pub wal_config: AsyncWalConfig,
    pub telemetry_config: AsyncWalConfig,
}

impl TradFi200PaperConfig {
    pub fn new(state_dir: impl AsRef<Path>, engine: TradFi200Config) -> Self {
        Self {
            state_dir: state_dir.as_ref().to_path_buf(),
            engine,
            session_loss_bps: 600,
            wal_config: AsyncWalConfig::durable_wal(),
            telemetry_config: AsyncWalConfig::paper_default(),
        }
    }
}

/// Paper-only operational session wrapping [`TradFi200Engine`] and lock-free [`AsyncWalSink`]s.
pub struct TradFi200PaperSession {
    engine: TradFi200Engine,
    wal_path: PathBuf,
    telemetry_path: PathBuf,
    wal_sink: AsyncWalSink,
    telemetry_sink: AsyncWalSink,
}

impl TradFi200PaperSession {
    /// Start or recover a paper session in `cfg.state_dir`.
    ///
    /// If `decisions.wal` already exists, all previously committed decisions are restored
    /// before opening the append sink so replayed bars are deduplicated idempotently.
    pub fn open_or_recover(
        specs: Vec<SymbolSpec>,
        cfg: TradFi200PaperConfig,
    ) -> Result<Self, TradFi200Error> {
        fs::create_dir_all(&cfg.state_dir)
            .map_err(|err| TradFi200Error::Io(format!("create state dir: {err}")))?;
        let wal_path = cfg.state_dir.join("decisions.wal");
        let telemetry_path = cfg.state_dir.join("telemetry.jsonl");

        let mut engine = TradFi200Engine::with_options(
            specs,
            cfg.engine,
            false, // paper session runs on live timestamps
            cfg.session_loss_bps,
        )?;

        if wal_path.exists() {
            let text = fs::read_to_string(&wal_path)
                .map_err(|err| TradFi200Error::Io(format!("read wal: {err}")))?;
            let mut restored = Vec::new();
            for (idx, line) in text.lines().enumerate() {
                if line.trim().is_empty() {
                    continue;
                }
                let rec: TradFi200WalRecord = serde_json::from_str(line).map_err(|err| {
                    TradFi200Error::Io(format!("corrupt wal line {}: {err}", idx + 1))
                })?;
                if let TradFi200WalRecord::Decision(committed) = rec {
                    restored.push(committed);
                }
            }
            engine.restore_committed(restored)?;
        }

        let wal_sink = AsyncWalSink::open(&wal_path, cfg.wal_config)?;
        let telemetry_sink = AsyncWalSink::open(&telemetry_path, cfg.telemetry_config)?;

        Ok(Self {
            engine,
            wal_path,
            telemetry_path,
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

    pub fn push_bar(
        &mut self,
        symbol: &Symbol,
        obs: Observation<ResampledBar>,
    ) -> Result<(), TradFi200Error> {
        self.engine.push_bar(symbol, obs)
    }

    pub fn push_funding(
        &mut self,
        symbol: &Symbol,
        obs: Observation<FundingRow>,
    ) -> Result<(), TradFi200Error> {
        self.engine.push_funding(symbol, obs)
    }

    pub fn push_basis(
        &mut self,
        symbol: &Symbol,
        obs: Observation<BasisRow>,
    ) -> Result<(), TradFi200Error> {
        self.engine.push_basis(symbol, obs)
    }

    pub fn push_cross_asset(
        &mut self,
        symbol: &Symbol,
        obs: Observation<CrossAssetSnapshot>,
    ) -> Result<(), TradFi200Error> {
        self.engine.push_cross_asset(symbol, obs)
    }

    /// Evaluate one portfolio step and emit newly committed decisions + telemetry via
    /// the lock-free [`AsyncWalSink`]s without opening any files on the hot path.
    pub fn on_bar_step(
        &mut self,
        decision: DecisionTime,
        active_symbols: &[Symbol],
        opens_for_pending: Option<(UtcMicros, &OpenMarks)>,
    ) -> Result<PortfolioStepOutcome, TradFi200Error> {
        let outcome =
            self.engine
                .evaluate_portfolio(decision, active_symbols, opens_for_pending)?;

        for step in outcome.decisions.values() {
            if step.duplicate_suppressed {
                continue;
            }
            if let Some(committed) = self
                .engine
                .committed_decisions()
                .get(&step.decision.decision_key())
            {
                let line = serde_json::to_string(&TradFi200WalRecord::Decision(committed.clone()))
                    .map_err(|err| TradFi200Error::Io(err.to_string()))?;
                self.wal_sink.write_line(&line)?;
            }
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
        self.wal_sink.flush()?;
        self.telemetry_sink.flush()?;
        Ok(())
    }

    pub fn shutdown(self) -> Result<(AsyncWalStats, AsyncWalStats), TradFi200Error> {
        let wal_stats = self.wal_sink.shutdown()?;
        let tele_stats = self.telemetry_sink.shutdown()?;
        Ok((wal_stats, tele_stats))
    }
}
