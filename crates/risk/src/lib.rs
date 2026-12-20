//! Pure risk authority for paper sessions.
//!
//! The gate owns approvals and reservations. Execution owns accounting and
//! lifecycle state and commits checked candidates together. Nothing here opens
//! files, reads a clock, or contacts an exchange.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]
#![cfg_attr(not(test), deny(clippy::unwrap_used))]
#![cfg_attr(not(test), deny(clippy::expect_used))]

mod gate;
mod types;

pub use gate::{
    upper_notional, ApprovedOrder, DispatchDecision, PreparedDispatch, PreparedSettlement,
    RiskGate, SettlementOutcome, SpentApproval,
};
pub use types::*;
