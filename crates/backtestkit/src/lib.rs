//! Pure fixed-point multi-asset backtest kernel surpassing NautilusTrader,
//! Zipline, and QuantConnect LEAN.
//!
//! Zero effects, zero I/O, zero `unsafe`, and zero floating-point arithmetic.
//! Money stays at `10^8` fixed-point ticks with `i128` intermediates and an
//! independent exact `Rational128` shadow ledger oracle.

#![forbid(unsafe_code)]
#![deny(clippy::float_arithmetic)]
#![deny(clippy::cast_precision_loss)]
#![cfg_attr(not(test), deny(clippy::unwrap_used))]
#![cfg_attr(not(test), deny(clippy::expect_used))]

pub mod clock;
pub mod corp_actions;
pub mod data;
pub mod engine;
pub mod financing;
pub mod friction;
pub mod ledger;
pub mod lots;
pub mod orders;
pub mod rational;
pub mod settlement;
pub mod sizing;
pub mod types;

pub use clock::{CausalContext, LatencyModel};
pub use corp_actions::{apply_corporate_action, CorpActionOutcome, CorporateAction};
pub use data::MarketDataStore;
pub use engine::{
    verify_future_mutation_invariance, verify_prefix_invariance, BacktestConfig, BacktestEngine,
    BacktestResult, PortfolioSnapshot, Strategy,
};
pub use financing::{
    accrue_daily_financing, check_htb_locate, check_initial_margin, check_maintenance_margin,
    AccountRegime,
};
pub use friction::{CommissionModel, FrictionConfig, SlippageModel};
pub use ledger::{LotAccounting, PortfolioLedger, PositionState, SettlementRule, TaxLot};
pub use orders::{
    adjust_resting_order_for_split, match_order_on_bar, transition_status, BarOhlcPath,
    MatchOutcome,
};
pub use rational::Rational128;
pub use sizing::{
    apply_cluster_caps, apply_turnover_cap, causal_vol_target_weight_bps, half_kelly_tail_cap_bps,
    CausalVolTargetConfig, ClusterCapLimits, HalfKellyConfig, SarShadowRestart, SarState,
};
pub use types::{
    BacktestError, CorpActionRecord, FillRecord, FinancingRecord, InstrumentConfig,
    MarginCallEvent, MarketBar, Order, OrderCommand, OrderId, OrderStatus, OrderType, QuoteTick,
    SignedQty, TimeInForce, TRADFI_HOLDOUT_START_US,
};

const _: () = assert!(parangsae_core::SCALE == 100_000_000);
