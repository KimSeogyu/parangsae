//! Portfolio Margin risk authority for multi-symbol funding carry.
//!
//! The gate turns portfolio snapshots into a risk mode and issues single-use
//! slice approvals. Modes only escalate on their own: `Normal` to
//! `DeleverOnly` to `Halted`. Only `operator_reset` de-escalates. Every halt
//! bumps the `HaltEpoch`, and a reset never rewinds it, so an approval issued
//! before a halt can never dispatch. Risk-reducing slices stay approvable in
//! every mode, so a halt cannot deadlock an unwind.

#![deny(clippy::float_arithmetic)]

use std::collections::BTreeSet;
use std::fmt;
use std::sync::Arc;

use parangsae_core::{Qty, Symbol};

use crate::types::{HaltEpoch, Mono};

const BPS: i128 = 10_000;

/// Thresholds in basis points. `PmRiskGate::new` validates their ordering.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmRiskLimits {
    /// `uniMMR` at or below this enters `DeleverOnly` (25_000 = 2.50x).
    pub uni_mmr_delever_bps: u64,
    /// `uniMMR` at or below this halts (18_000 = 1.80x). Below delever.
    pub uni_mmr_emergency_bps: u64,
    /// Drawdown at or above this enters `DeleverOnly` (400 = 4.0%).
    pub drawdown_delever_bps: u32,
    /// Drawdown at or above this halts (600 = 6.0%). Above delever.
    pub drawdown_emergency_bps: u32,
    /// Largest projected symbol share of portfolio notional (4_000 = 40.0%).
    pub max_symbol_weight_bps: u32,
    /// Smallest USDT buffer that still permits opening (1_000 = 10.0%).
    pub min_usdt_buffer_bps: i64,
    /// Largest notional per opening slice. Bounds unhedged exposure per slice.
    pub max_slice_notional_ticks: i64,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum PmHaltCause {
    HedgeRetryExhausted,
    UniMmrEmergency,
    DrawdownEmergency,
    ReconciliationMismatch,
    ExternalWatchdog,
    ManualKill,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum PmRiskMode {
    Normal,
    DeleverOnly,
    Halted(PmHaltCause),
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum PmSliceIntent {
    OpenCarry,
    ReduceCarry,
    AutoFlattenPerp,
}

/// A raw slice request is data. Only a [`PmApprovedSlice`] grants dispatch.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmSliceRequest {
    pub symbol: Symbol,
    pub intent: PmSliceIntent,
    pub qty: Qty,
    pub notional_ticks: i64,
    pub now: Mono,
}

/// One portfolio observation supplied by the owning engine.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct PmPortfolioSnapshot {
    pub equity_ticks: i64,
    /// `None` means the account carries no maintenance margin requirement.
    pub uni_mmr_bps: Option<u64>,
    pub usdt_buffer_bps: i64,
    /// Projected share of the requested symbol after the slice fills.
    pub symbol_notional_share_bps: u64,
    pub now: Mono,
}

/// Dispatch authority for one slice. There is no Clone, Copy, Default, or
/// public constructor, and every field is private.
///
/// ```compile_fail,E0599
/// let slice = parangsae_risk::pm_gate::PmApprovedSlice::default();
/// ```
/// ```compile_fail,E0599
/// fn duplicate(a: parangsae_risk::pm_gate::PmApprovedSlice) { let _ = a.clone(); }
/// ```
/// ```compile_fail,E0616
/// fn change(a: &mut parangsae_risk::pm_gate::PmApprovedSlice) {
///     a.epoch = parangsae_risk::HaltEpoch::ZERO;
/// }
/// ```
#[must_use]
#[derive(Debug)]
pub struct PmApprovedSlice {
    issuer: Arc<()>,
    request: PmSliceRequest,
    ticket: u64,
    epoch: HaltEpoch,
    issued_at: Mono,
}

impl PmApprovedSlice {
    pub fn request(&self) -> &PmSliceRequest {
        &self.request
    }
    pub const fn halt_epoch(&self) -> HaltEpoch {
        self.epoch
    }
    pub const fn approved_at(&self) -> Mono {
        self.issued_at
    }
}

/// Evidence that a slice was dispatched, without authority to dispatch again.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmSpentApproval {
    pub request: PmSliceRequest,
    pub epoch: HaltEpoch,
    pub approved_at: Mono,
    pub consumed_at: Mono,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PmRiskError {
    InvalidLimits,
    InvalidEquity,
    InvalidQuantity,
    InvalidNotional,
    ClockWentBackwards,
    ModeBlocksOpen(PmRiskMode),
    SliceNotionalLimit,
    ConcentrationLimit,
    UsdtBufferLow,
    ForeignApproval,
    EpochMismatch,
    UnknownTicket,
    ResetUnsafe,
    EpochExhausted,
    Overflow,
}

impl fmt::Display for PmRiskError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{self:?}")
    }
}
impl std::error::Error for PmRiskError {}

/// What a snapshot demands, before mode stickiness applies.
enum Assessment {
    Safe,
    Delever,
    Emergency(PmHaltCause),
}

#[derive(Debug)]
pub struct PmRiskGate {
    issuer: Arc<()>,
    limits: PmRiskLimits,
    mode: PmRiskMode,
    epoch: HaltEpoch,
    /// Set when the epoch cannot advance. Refuses all authority for good.
    exhausted: bool,
    peak_equity_ticks: i64,
    last_now: Mono,
    next_ticket: u64,
    outstanding: BTreeSet<u64>,
}

impl PmRiskGate {
    pub fn new(limits: PmRiskLimits, initial_equity_ticks: i64) -> Result<Self, PmRiskError> {
        validate(&limits)?;
        if initial_equity_ticks <= 0 {
            return Err(PmRiskError::InvalidEquity);
        }
        Ok(Self {
            issuer: Arc::new(()),
            limits,
            mode: PmRiskMode::Normal,
            epoch: HaltEpoch::ZERO,
            exhausted: false,
            peak_equity_ticks: initial_equity_ticks,
            last_now: Mono::from_micros(0),
            next_ticket: 0,
            outstanding: BTreeSet::new(),
        })
    }

    pub const fn limits(&self) -> PmRiskLimits {
        self.limits
    }
    pub const fn mode(&self) -> PmRiskMode {
        self.mode
    }
    pub const fn halt_epoch(&self) -> HaltEpoch {
        self.epoch
    }
    pub const fn peak_equity_ticks(&self) -> i64 {
        self.peak_equity_ticks
    }

    pub fn observe_snapshot(
        &mut self,
        snap: &PmPortfolioSnapshot,
    ) -> Result<PmRiskMode, PmRiskError> {
        self.advance_clock(snap.now)?;
        self.peak_equity_ticks = self.peak_equity_ticks.max(snap.equity_ticks);
        if matches!(self.mode, PmRiskMode::Halted(_)) {
            return Ok(self.mode);
        }
        match assess(&self.limits, self.peak_equity_ticks, snap) {
            Assessment::Emergency(cause) => {
                self.latch_halt(cause);
            }
            Assessment::Delever if self.mode == PmRiskMode::Normal => {
                self.mode = PmRiskMode::DeleverOnly;
            }
            Assessment::Delever | Assessment::Safe => {}
        }
        Ok(self.mode)
    }

    /// Halts and invalidates every approval issued so far, even when the gate
    /// is already halted. Epoch exhaustion refuses authority instead of wrapping.
    pub fn latch_halt(&mut self, cause: PmHaltCause) -> HaltEpoch {
        if !matches!(self.mode, PmRiskMode::Halted(_)) {
            self.mode = PmRiskMode::Halted(cause);
        }
        match self.epoch.checked_next() {
            Some(epoch) => self.epoch = epoch,
            None => self.exhausted = true,
        }
        self.outstanding.clear();
        self.epoch
    }

    pub fn request_slice(
        &mut self,
        req: PmSliceRequest,
        snap: &PmPortfolioSnapshot,
    ) -> Result<PmApprovedSlice, PmRiskError> {
        if self.exhausted {
            return Err(PmRiskError::EpochExhausted);
        }
        self.observe_snapshot(snap)?;
        if self.exhausted {
            return Err(PmRiskError::EpochExhausted);
        }
        self.advance_clock(req.now)?;
        if req.qty.ticks() <= 0 {
            return Err(PmRiskError::InvalidQuantity);
        }
        if req.intent == PmSliceIntent::OpenCarry {
            self.check_open(&req, snap)?;
        }
        let ticket = self.next_ticket;
        self.next_ticket = ticket.checked_add(1).ok_or(PmRiskError::Overflow)?;
        self.outstanding.insert(ticket);
        Ok(PmApprovedSlice {
            issuer: Arc::clone(&self.issuer),
            issued_at: req.now,
            request: req,
            ticket,
            epoch: self.epoch,
        })
    }

    pub fn consume_for_dispatch(
        &mut self,
        approval: PmApprovedSlice,
        now: Mono,
    ) -> Result<PmSpentApproval, PmRiskError> {
        if !Arc::ptr_eq(&self.issuer, &approval.issuer) {
            return Err(PmRiskError::ForeignApproval);
        }
        if self.exhausted {
            return Err(PmRiskError::EpochExhausted);
        }
        if approval.epoch != self.epoch {
            return Err(PmRiskError::EpochMismatch);
        }
        if now < approval.issued_at {
            return Err(PmRiskError::ClockWentBackwards);
        }
        self.advance_clock(now)?;
        if !self.outstanding.remove(&approval.ticket) {
            return Err(PmRiskError::UnknownTicket);
        }
        if approval.request.intent == PmSliceIntent::OpenCarry && self.mode != PmRiskMode::Normal {
            return Err(PmRiskError::ModeBlocksOpen(self.mode));
        }
        Ok(PmSpentApproval {
            request: approval.request,
            epoch: approval.epoch,
            approved_at: approval.issued_at,
            consumed_at: now,
        })
    }

    /// Returns the gate to `Normal`, or to `DeleverOnly` while `uniMMR` sits in
    /// the delever band. The operator accepts the realized loss: the peak
    /// equity watermark rebases to the snapshot equity. The epoch stays where
    /// it is, so approvals from before the halt stay invalid.
    pub fn operator_reset(&mut self, snap: &PmPortfolioSnapshot) -> Result<(), PmRiskError> {
        if self.exhausted {
            return Err(PmRiskError::EpochExhausted);
        }
        if snap.now < self.last_now {
            return Err(PmRiskError::ClockWentBackwards);
        }
        if snap.equity_ticks <= 0 {
            return Err(PmRiskError::ResetUnsafe);
        }
        let mode = match assess(&self.limits, snap.equity_ticks, snap) {
            Assessment::Emergency(_) => return Err(PmRiskError::ResetUnsafe),
            Assessment::Delever => PmRiskMode::DeleverOnly,
            Assessment::Safe => PmRiskMode::Normal,
        };
        self.last_now = snap.now;
        self.peak_equity_ticks = snap.equity_ticks;
        self.mode = mode;
        Ok(())
    }

    fn check_open(
        &self,
        req: &PmSliceRequest,
        snap: &PmPortfolioSnapshot,
    ) -> Result<(), PmRiskError> {
        if self.mode != PmRiskMode::Normal {
            return Err(PmRiskError::ModeBlocksOpen(self.mode));
        }
        if req.notional_ticks <= 0 {
            return Err(PmRiskError::InvalidNotional);
        }
        if req.notional_ticks > self.limits.max_slice_notional_ticks {
            return Err(PmRiskError::SliceNotionalLimit);
        }
        if snap.symbol_notional_share_bps > u64::from(self.limits.max_symbol_weight_bps) {
            return Err(PmRiskError::ConcentrationLimit);
        }
        if snap.usdt_buffer_bps < self.limits.min_usdt_buffer_bps {
            return Err(PmRiskError::UsdtBufferLow);
        }
        Ok(())
    }

    fn advance_clock(&mut self, now: Mono) -> Result<(), PmRiskError> {
        if now < self.last_now {
            return Err(PmRiskError::ClockWentBackwards);
        }
        self.last_now = now;
        Ok(())
    }
}

fn validate(limits: &PmRiskLimits) -> Result<(), PmRiskError> {
    let max_bps = BPS.unsigned_abs();
    let ordered = limits.uni_mmr_emergency_bps > 0
        && limits.uni_mmr_emergency_bps < limits.uni_mmr_delever_bps
        && limits.drawdown_delever_bps > 0
        && limits.drawdown_delever_bps < limits.drawdown_emergency_bps
        && u128::from(limits.drawdown_emergency_bps) <= max_bps
        && limits.max_symbol_weight_bps > 0
        && u128::from(limits.max_symbol_weight_bps) <= max_bps
        && limits.min_usdt_buffer_bps >= 0
        && limits.max_slice_notional_ticks > 0;
    if ordered {
        Ok(())
    } else {
        Err(PmRiskError::InvalidLimits)
    }
}

/// `uniMMR` takes precedence when both measures breach the emergency line.
fn assess(limits: &PmRiskLimits, peak: i64, snap: &PmPortfolioSnapshot) -> Assessment {
    let drawdown = drawdown_bps(peak, snap.equity_ticks);
    let mmr_at = |line: u64| snap.uni_mmr_bps.is_some_and(|mmr| mmr <= line);
    if mmr_at(limits.uni_mmr_emergency_bps) {
        Assessment::Emergency(PmHaltCause::UniMmrEmergency)
    } else if drawdown >= limits.drawdown_emergency_bps {
        Assessment::Emergency(PmHaltCause::DrawdownEmergency)
    } else if mmr_at(limits.uni_mmr_delever_bps) || drawdown >= limits.drawdown_delever_bps {
        Assessment::Delever
    } else {
        Assessment::Safe
    }
}

/// Drawdown from the peak, rounded up so a fractional breach still trips.
/// Saturates at `u32::MAX` when equity falls far below zero.
fn drawdown_bps(peak: i64, equity: i64) -> u32 {
    if equity >= peak || peak <= 0 {
        return 0;
    }
    let loss = i128::from(peak) - i128::from(equity);
    let peak = i128::from(peak);
    let scaled = loss * BPS;
    let bps = scaled / peak + i128::from(scaled % peak != 0);
    u32::try_from(bps).unwrap_or(u32::MAX)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn test_limits() -> PmRiskLimits {
        PmRiskLimits {
            uni_mmr_delever_bps: 25_000,
            uni_mmr_emergency_bps: 18_000,
            drawdown_delever_bps: 400,
            drawdown_emergency_bps: 600,
            max_symbol_weight_bps: 4_000,
            min_usdt_buffer_bps: 1_000,
            max_slice_notional_ticks: 5_000,
        }
    }

    fn test_snap(now: u64, uni_mmr_bps: Option<u64>) -> PmPortfolioSnapshot {
        PmPortfolioSnapshot {
            equity_ticks: 100_000,
            uni_mmr_bps,
            usdt_buffer_bps: 1_500,
            symbol_notional_share_bps: 2_000,
            now: Mono::from_micros(now),
        }
    }

    fn test_req(intent: PmSliceIntent, now: u64) -> PmSliceRequest {
        PmSliceRequest {
            symbol: Symbol::new("ETHUSDT").unwrap(),
            intent,
            qty: Qty::from_ticks(10).unwrap(),
            notional_ticks: 1_000,
            now: Mono::from_micros(now),
        }
    }

    #[test]
    fn request_slice_refuses_all_intents_once_epoch_is_exhausted() {
        let mut gate = PmRiskGate::new(test_limits(), 100_000).unwrap();
        gate.epoch = HaltEpoch::MAX;
        gate.latch_halt(PmHaltCause::ManualKill);
        assert!(gate.exhausted);

        let snap = test_snap(10, Some(40_000));
        for intent in [
            PmSliceIntent::OpenCarry,
            PmSliceIntent::ReduceCarry,
            PmSliceIntent::AutoFlattenPerp,
        ] {
            assert_eq!(
                gate.request_slice(test_req(intent, 10), &snap).unwrap_err(),
                PmRiskError::EpochExhausted
            );
        }
        assert!(gate.outstanding.is_empty());
    }

    #[test]
    fn request_slice_refuses_when_snapshot_observation_exhausts_epoch() {
        let mut gate = PmRiskGate::new(test_limits(), 100_000).unwrap();
        gate.epoch = HaltEpoch::MAX;
        let emergency = test_snap(10, Some(18_000));
        assert_eq!(
            gate.request_slice(test_req(PmSliceIntent::ReduceCarry, 10), &emergency)
                .unwrap_err(),
            PmRiskError::EpochExhausted
        );
        assert!(gate.exhausted);
        assert!(gate.outstanding.is_empty());
    }
}
