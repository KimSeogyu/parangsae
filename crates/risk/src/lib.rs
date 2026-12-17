//! Pure risk authority for single-symbol and multi-symbol TradFi paper sessions.
//!
//! The gate owns approvals and reservations. Execution owns accounting and
//! lifecycle state and commits checked candidates together. Nothing here opens
//! files, reads a clock, or contacts an exchange. The bounded RiskGate TLA+
//! model is design evidence, not a proof of this runtime implementation.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]
#![cfg_attr(not(test), deny(clippy::unwrap_used))]

mod gate;
pub mod pm_gate;
pub mod tradfi_gate;
mod types;

pub use gate::{
    upper_notional, ApprovedOrder, DispatchDecision, PreparedDispatch, PreparedSettlement,
    RiskGate, SettlementOutcome, SpentApproval,
};
pub use tradfi_gate::{
    AssetCluster, ClusterLimit, InstrumentRiskRule, MultiPreparedDispatch, MultiPreparedSettlement,
    MultiSymbolReconciliation, MultiSymbolRiskConfig, MultiSymbolRiskContext, MultiSymbolRiskGate,
    MultiSymbolSnapshot,
};
pub use types::*;
