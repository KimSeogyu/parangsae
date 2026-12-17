//! Causal targets, features, and the 200-generator Binance TradFi signal engine.
//!
//! Legacy v0 APIs (`tsmom`, `funding_z`, `volregime`) remain intact and backwards-compatible.
//! The 200-generator hierarchical engine (`evaluate_all_200`, `evaluate_all_200_into`,
//! `evaluate_slab`) reads exclusively from [`CausalFrame`], computes a shared [`FeatureSlab`]
//! once per symbol-bar using `libm` soft-floats, and emits pure fixed-point
//! [`parangsae_core::SignalBundle`] and [`parangsae_core::RegimeMetrics`] with zero `f64`
//! crossing the crate boundary.
//!
//! The proptests in this crate sample invariants. They are not a proof.

#![forbid(unsafe_code)]

mod bars;
mod feature;
mod frame;
mod funding;
mod funding_z;
mod kernels;
mod output;
mod rank;
mod registry;
mod slab;
mod target;
mod tsmom;
mod volregime;
mod window;

pub use feature::FeatureOutput;
pub use frame::{
    basis_observation, AssetCluster, BasisRow, CausalFeed, CausalFrame, CausalFrameBuilder,
    CrossAssetSnapshot, InstrumentMeta, PairId,
};
pub use funding::{funding_observation, FundingRow};
pub use funding_z::{
    drive_funding_z, drive_tradfi_funding_z, FundingZ, TradFiFundingZ, PROD_MAX_AGE_US,
    SPECIAL_DIVIDEND_MASK_US,
};
pub use kernels::KernelKind;
pub use output::{Decision, FlatReason, ParamError, SignalError, SignalOutput};
pub use rank::{Rank, RankError, RANK_SCALE};
pub use registry::{
    compute_regime_metrics, evaluate_all_200, evaluate_all_200_into, evaluate_slab, spec_by_id,
    SignalEvaluation, SignalSpec, REGISTRY,
};
pub use slab::{extract_feature_slab, DcState, FeatureScratch, FeatureSlab};
pub use target::{Target, TargetError, TARGET_SCALE};
pub use tsmom::Tsmom;
pub use volregime::VolRegime;
pub use window::{drive, drive_feature, CausalFeature, CausalSignal, CausalWindow, WindowError};

/// Target signals the engine may trade.
pub const TARGET_IDS: &[&str] = &["tsmom", "funding_z"];

/// Features. The engine must not treat these as a position.
pub const FEATURE_IDS: &[&str] = &["volregime"];

/// Every id this crate ships. `TARGET_IDS` and `FEATURE_IDS` partition it.
pub const SIGNAL_IDS: &[&str] = &["tsmom", "volregime", "funding_z"];
