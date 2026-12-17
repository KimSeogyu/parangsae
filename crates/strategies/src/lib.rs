//! Pure fixed-point TradFi strategy aggregation and attribution.
//!
//! This crate sits downstream of `parangsae-core`, `parangsae-signals`, and
//! `parangsae-regime`. It stays outside `FloatAllowed` in
//! `spec/arch/ArchitecturePolicy.tla`: zero floating-point arithmetic, zero I/O,
//! and zero unsafe code.

#![forbid(unsafe_code)]

pub mod aggregate;
pub mod config;
pub mod decision;

pub use aggregate::aggregate;
pub use config::{AggregationConfig, ALPHA_FAMILY_COUNT, MAX_SUBCLUSTERS_PER_FAMILY};
pub use decision::{
    DecisionAttribution, DecisionFlatReason, StrategyDecision, StrategyError, TransitionKind,
};
