//! Order lifecycle for paper execution.
//!
//! State changes go through [`transition`]. [`demo`] builds signed offline
//! query/cancel data without a transport. The offline paper engine binds the
//! actual RiskGate to lifecycle and fixed-point accounting.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]

mod authority;
mod book;
pub mod carry;
mod config;
pub mod demo;
mod error;
mod ids;
mod lifecycle;
mod paper;
mod paper_event;
pub mod papi;
pub mod pm_carry;
mod signing;

pub(crate) const BPS: i128 = 10_000;

pub(crate) fn same_observation<T: PartialEq>(
    left: &parangsae_core::Observation<T>,
    right: &parangsae_core::Observation<T>,
) -> bool {
    left.value() == right.value()
        && left.timestamps().event_ts == right.timestamps().event_ts
        && left.timestamps().available_ts == right.timestamps().available_ts
}

pub use authority::{Elapsed, Mono, NotFoundAuthority};
pub use book::{Alert, BookError, HaltCause, HaltEpoch, HaltSink, OrderBook};
pub use config::{ApprovalTiming, ExecutionConfig, PositiveMicros};
pub use error::ConfigError;
pub use ids::{Attempt, ClientOrderId, IdError, IntentId, MaxAttempts};
pub use lifecycle::{
    transition, CellContext, Checkpoint, Event, OrderProgress, OrderState, ProgressError,
    TransitionError, ValidatedEvent,
};
pub use paper::{PaperEngine, PaperError, PaperOutcome, PaperSession, PaperSnapshot};
pub use paper_event::{
    PaperAction, PaperCommand, PaperFill, PaperInputError, PaperOrderSnapshot, PaperReport,
    PaperTerminal, PaperTerminalCut,
};
