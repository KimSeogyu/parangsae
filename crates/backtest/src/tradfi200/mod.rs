//! End-to-end 200-signal Binance TradFi backtest, streaming/batch parity engine,
//! lock-free async WAL sink, TLA+ trace exporter, and paper-mode session runner.
//!
//! All monetary accounting, signal aggregation, regime classification, portfolio caps,
//! and risk gating run in pure checked fixed-point integers (`10^8` ticks). No live
//! order submission route exists in this module.

pub mod async_wal;
pub mod batch;
pub mod engine;
pub mod paper;
pub mod types;

pub use async_wal::{AsyncWalConfig, AsyncWalError, AsyncWalSink, AsyncWalStats};
pub use batch::{run_batch, run_sweep, BatchRunResult, PreparedSymbolTape, PreparedTradFiTape};
pub use engine::{CommittedDecision, SymbolStreamState, TradFi200Engine};
pub use paper::{TradFi200PaperConfig, TradFi200PaperSession, TradFi200WalRecord};
pub use types::{
    check_not_holdout_path, d1_decision_us, d1_rth_open_us, enforce_crypto_fence,
    enforce_tradfi_fence, to_risk_cluster, to_strategy_cluster, BacktestSummary, ExecutedTrade,
    ExecutionBatch, OpenMarks, PortfolioStepOutcome, SymbolDecisionStep, SymbolSpec,
    TlaTraceEventKind, TlaTraceRecord, TradFi200Config, TradFi200Error, CRYPTO_HOLDOUT_START_US,
    FORBIDDEN_HOLDOUT_DIRS, TRADFI_HOLDOUT_START_US,
};
