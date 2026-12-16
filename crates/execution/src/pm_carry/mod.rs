//! Two-leg sliced maker-taker execution for multi-symbol Portfolio Margin carry.
//!
//! Each symbol runs one [`PmSliceFsm`]. A slice rests a post-only perp maker,
//! hedges every perp fill with a spot IOC, retries a missed hedge a bounded
//! number of times inside a bounded window, and otherwise market-closes the
//! unhedged perp delta and latches a `HaltEpoch`. At most one slice per symbol
//! is active, so unhedged exposure never exceeds one slice.
//!
//! [`PmCarryEngine`] binds the FSMs to `PmRiskGate`, `PmCarryLedger`, and
//! `PmUniverse`. Every perp order, the auto-close included, spends a single-use
//! gate approval. Nothing here reads a clock, opens a socket, or uses floats:
//! every timestamp is an injected `Mono` and every amount is scale-`10^8`.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

mod engine;
mod fsm;
mod types;

pub use engine::{PmCarryEngine, PmPreparedSlice};
pub use fsm::{Directive, PmSliceFsm, SliceOrder, SlicePhase, Transition};
pub use types::*;
