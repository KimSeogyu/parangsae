//! Pure fixed-point TradFi strategy aggregation, idempotent decision keys,
//! portfolio factor caps, and attribution.
//!
//! This crate sits downstream of `parangsae-core`, `parangsae-signals`, and
//! `parangsae-regime`. It stays outside `FloatAllowed` in
//! `spec/arch/ArchitecturePolicy.tla`: zero floating-point arithmetic, zero I/O,
//! and zero unsafe code.

#![forbid(unsafe_code)]

pub mod aggregate;
pub mod config;
pub mod decision;
pub mod key;
pub mod portfolio;

pub use aggregate::{aggregate, aggregate_for_symbol, aggregate_with_version};
pub use config::{AggregationConfig, ALPHA_FAMILY_COUNT, MAX_SUBCLUSTERS_PER_FAMILY};
pub use decision::{
    DecisionAttribution, DecisionFlatReason, StrategyDecision, StrategyError, TransitionKind,
};
pub use key::{
    compute_decision_key, compute_symbol_decision_key, DecisionKey, DECISION_KEY_DOMAIN,
    ENGINE_VERSION,
};
pub use portfolio::{
    allocate_portfolio, AllocatedTarget, AssetCluster, CapGroup, ClusterExposure,
    PortfolioAllocation, PortfolioCapConfig, SymbolDecisionInput,
};
