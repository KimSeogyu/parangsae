//! Commands, errors, policy, and trace records for the PM carry engine.

use std::fmt;

use parangsae_core::pm_universe::PmUniverseError;
use parangsae_core::{Price, Qty, Side, Symbol};
use parangsae_risk::pm_gate::{PmRiskError, PmRiskMode, PmSliceIntent};
use parangsae_sim::pm_carry::PmAccountingError;
use serde::{Deserialize, Serialize};

/// Engine-assigned slice number, unique for the life of one engine.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct SliceId(u64);

impl SliceId {
    pub(crate) const fn new(value: u64) -> Self {
        Self(value)
    }
    pub const fn get(self) -> u64 {
        self.0
    }
}

/// What a carry slice does to the position. The auto-close is not a slice
/// intent: only the engine starts it, and only after a hedge failure.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum CarryIntent {
    /// Perp sell maker, hedged by a spot buy.
    OpenCarry,
    /// Perp buy maker (reduce-only), hedged by a spot sell.
    ReduceCarry,
}

impl CarryIntent {
    pub const fn risk_intent(self) -> PmSliceIntent {
        match self {
            Self::OpenCarry => PmSliceIntent::OpenCarry,
            Self::ReduceCarry => PmSliceIntent::ReduceCarry,
        }
    }
    pub const fn perp_side(self) -> Side {
        match self {
            Self::OpenCarry => Side::Sell,
            Self::ReduceCarry => Side::Buy,
        }
    }
    pub const fn spot_side(self) -> Side {
        match self {
            Self::OpenCarry => Side::Buy,
            Self::ReduceCarry => Side::Sell,
        }
    }
    /// The market order that undoes an unhedged perp delta. It trades
    /// against the maker side: buy back a new short, or re-sell a covered one.
    pub const fn flatten_side(self) -> Side {
        match self {
            Self::OpenCarry => Side::Buy,
            Self::ReduceCarry => Side::Sell,
        }
    }
}

/// Bounded spot-hedge retry policy.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct HedgePolicy {
    /// Spot IOC retries after the first attempt misses.
    pub max_hedge_retries: u8,
    /// Longest time an unhedged perp delta may stay open, from its first fill.
    pub hedge_retry_window_us: u64,
}

impl Default for HedgePolicy {
    /// Three retries inside three seconds, per the carry blueprint.
    fn default() -> Self {
        Self {
            max_hedge_retries: 3,
            hedge_retry_window_us: 3_000_000,
        }
    }
}

/// One order instruction for the venue adapter. The engine never sends it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PmExecAction {
    /// Post-only USD-M limit order. `reduce_only` is set for `ReduceCarry`.
    SubmitPerpMaker {
        slice_id: SliceId,
        symbol: Symbol,
        side: Side,
        qty: Qty,
        limit_price: Price,
        reduce_only: bool,
    },
    /// Cross Margin spot IOC hedging the unhedged perp delta.
    SubmitSpotIoc {
        slice_id: SliceId,
        symbol: Symbol,
        side: Side,
        qty: Qty,
    },
    /// Cancels every resting order on both the USD-M and the margin book.
    CancelAllOpen,
    /// USD-M market order closing the unhedged perp delta of a failed hedge.
    SubmitPerpMarketAutoFlatten {
        slice_id: SliceId,
        symbol: Symbol,
        side: Side,
        qty: Qty,
    },
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum PmExecError {
    InvalidConfig,
    UnknownSymbol,
    ClockWentBackwards,
    ZeroQuantity,
    /// The symbol already has an active slice.
    SliceActive,
    /// The quantized slice is larger than the symbol's slice cap.
    SliceQtyLimit,
    /// A reduce slice is larger than the hedged position.
    InsufficientPosition,
    /// A fill is larger than the quantity it answers.
    OverFill,
    /// The event does not apply in the symbol's current phase.
    UnexpectedEvent(PhaseTag),
    /// Operator reset refused while a perp delta is still unhedged.
    UnhedgedExposure,
    Overflow,
    Risk(PmRiskError),
    Ledger(PmAccountingError),
    Universe(PmUniverseError),
}

impl fmt::Display for PmExecError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{self:?}")
    }
}
impl std::error::Error for PmExecError {}

impl From<PmRiskError> for PmExecError {
    fn from(err: PmRiskError) -> Self {
        Self::Risk(err)
    }
}
impl From<PmAccountingError> for PmExecError {
    fn from(err: PmAccountingError) -> Self {
        Self::Ledger(err)
    }
}
impl From<PmUniverseError> for PmExecError {
    fn from(err: PmUniverseError) -> Self {
        Self::Universe(err)
    }
}

/// Phase names as written in `PmCarrySliceTrace.tla`.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum PhaseTag {
    Idle,
    PerpMakerWorking,
    AwaitingSpotHedge,
    AutoFlatteningPerp,
    Completed,
    Canceled,
    FlattenedAndHalted,
}

/// Risk modes without their halt cause, as the trace spec names them.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum RiskModeTag {
    Normal,
    DeleverOnly,
    EmergencyUnwind,
    Halted,
}

impl From<PmRiskMode> for RiskModeTag {
    fn from(mode: PmRiskMode) -> Self {
        match mode {
            PmRiskMode::Normal => Self::Normal,
            PmRiskMode::DeleverOnly => Self::DeleverOnly,
            PmRiskMode::EmergencyUnwind => Self::EmergencyUnwind,
            PmRiskMode::Halted(_) => Self::Halted,
        }
    }
}

/// The engine input that produced a trace record.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub enum PmTraceAction {
    PrepareSlice,
    DispatchSlice,
    PerpFill,
    MakerCanceled,
    SpotHedgeFilled,
    SpotHedgeMissed,
    AutoFlatten,
    FlattenFill,
    CancelAll,
    Mark,
    Funding,
    Interest,
    Tick,
    Watchdog,
    OperatorReset,
}

/// One state record for TLC trace validation. Each record is the state of one
/// symbol after one engine action.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct PmTraceEvent {
    pub step: u64,
    pub symbol: String,
    pub action: PmTraceAction,
    pub phase: PhaseTag,
    pub risk_mode: RiskModeTag,
    pub halt_epoch: u64,
    /// Perp quantity not matched by spot, in `10^8` lots.
    pub unhedged_qty: i64,
    pub retries_used: u8,
}
