//! Binds the per-symbol slice FSMs to the PM risk gate, ledger, and universe.
//!
//! The engine is the only writer of its ledger and gate. Every venue, market,
//! and clock input takes an injected `Mono`, applies at most one ledger
//! effect, commits the FSM phase, closes any expired hedge window, and then
//! shows the gate a fresh portfolio snapshot. Preparing and dispatching a
//! slice take no clock; they act at the time of the last input. Any escalation out of `Normal` sends `CancelAllOpen`.
//! The trace grows by one record per symbol touched and is never truncated.

use std::collections::BTreeMap;

use parangsae_core::pm_universe::{quantize_hedge_qty, quantize_maker_price, PmUniverse};
use parangsae_core::{notional, Price, Qty, Ratio, Side, Symbol, SCALE};
use parangsae_risk::pm_gate::{
    PmApprovedSlice, PmHaltCause, PmPortfolioSnapshot, PmRiskGate, PmRiskMode, PmSliceIntent,
    PmSliceRequest,
};
use parangsae_risk::HaltEpoch;
use parangsae_sim::pm_carry::{PmCarryLedger, PmMarks, PmMmr};
use parangsae_sim::Cash;

use super::fsm::{Directive, PmSliceFsm, SliceOrder, SlicePhase, Transition};
use super::types::{
    CarryIntent, HedgePolicy, PhaseTag, PmExecAction, PmExecError, PmTraceAction, PmTraceEvent,
    SliceId,
};
use crate::Mono;

const BPS: i128 = 10_000;

/// A gate-approved slice not yet dispatched. It holds single-use authority,
/// so it has no Clone and no public constructor.
#[must_use]
#[derive(Debug)]
pub struct PmPreparedSlice {
    approval: PmApprovedSlice,
    intent: CarryIntent,
    limit_price: Price,
}

impl PmPreparedSlice {
    pub fn symbol(&self) -> &Symbol {
        &self.approval.request().symbol
    }
    pub fn qty(&self) -> Qty {
        self.approval.request().qty
    }
    pub const fn intent(&self) -> CarryIntent {
        self.intent
    }
    pub const fn limit_price(&self) -> Price {
        self.limit_price
    }
}

#[derive(Debug)]
pub struct PmCarryEngine {
    ledger: PmCarryLedger,
    gate: PmRiskGate,
    universe: PmUniverse,
    marks: PmMarks,
    slice_caps: BTreeMap<Symbol, Qty>,
    fsms: BTreeMap<Symbol, PmSliceFsm>,
    trace: Vec<PmTraceEvent>,
    next_slice: u64,
    now: Mono,
    last_snapshot: PmPortfolioSnapshot,
}

impl PmCarryEngine {
    /// `slice_caps` names the tradable symbols and the largest slice of each.
    /// Every one must be in the universe, the ledger, and `marks`.
    pub fn new(
        policy: HedgePolicy,
        slice_caps: BTreeMap<Symbol, Qty>,
        ledger: PmCarryLedger,
        gate: PmRiskGate,
        universe: PmUniverse,
        marks: PmMarks,
        now: Mono,
    ) -> Result<Self, PmExecError> {
        let known = |symbol: &Symbol| {
            universe.contains(symbol)
                && ledger.state().positions.contains_key(symbol)
                && marks.contains_key(symbol)
        };
        let caps_ok = slice_caps
            .iter()
            .all(|(symbol, cap)| cap.ticks() > 0 && known(symbol));
        if slice_caps.is_empty() || !caps_ok || policy.hedge_retry_window_us == 0 {
            return Err(PmExecError::InvalidConfig);
        }
        let fsms = slice_caps
            .keys()
            .map(|symbol| (symbol.clone(), PmSliceFsm::new(policy)))
            .collect();
        let mut engine = Self {
            ledger,
            gate,
            universe,
            marks,
            slice_caps,
            fsms,
            trace: Vec::new(),
            next_slice: 0,
            now,
            last_snapshot: PmPortfolioSnapshot {
                equity_ticks: 0,
                uni_mmr_bps: None,
                usdt_buffer_bps: 0,
                symbol_notional_share_bps: 0,
                now,
            },
        };
        let mut actions = Vec::new();
        engine.observe(&mut actions)?;
        Ok(engine)
    }

    pub const fn ledger(&self) -> &PmCarryLedger {
        &self.ledger
    }
    pub const fn marks(&self) -> &PmMarks {
        &self.marks
    }
    pub const fn risk_mode(&self) -> PmRiskMode {
        self.gate.mode()
    }
    pub const fn halt_epoch(&self) -> HaltEpoch {
        self.gate.halt_epoch()
    }
    pub const fn now(&self) -> Mono {
        self.now
    }
    pub const fn last_snapshot(&self) -> &PmPortfolioSnapshot {
        &self.last_snapshot
    }
    pub fn trace(&self) -> &[PmTraceEvent] {
        &self.trace
    }
    pub fn symbols(&self) -> impl Iterator<Item = &Symbol> {
        self.fsms.keys()
    }
    pub fn slice_cap(&self, symbol: &Symbol) -> Option<Qty> {
        self.slice_caps.get(symbol).copied()
    }
    pub fn phase(&self, symbol: &Symbol) -> Option<&SlicePhase> {
        self.fsms.get(symbol).map(PmSliceFsm::phase)
    }
    /// Perp lots not matched by spot. Zero for an unknown symbol.
    pub fn unhedged_qty(&self, symbol: &Symbol) -> i64 {
        self.phase(symbol).map_or(0, SlicePhase::unhedged_qty)
    }

    /// One JSON object per line, in record order.
    pub fn export_trace_jsonl(&self) -> Result<String, serde_json::Error> {
        let mut out = String::new();
        for event in &self.trace {
            out.push_str(&serde_json::to_string(event)?);
            out.push('\n');
        }
        Ok(out)
    }

    /// Quantizes the slice onto both legs' grids and asks the gate for
    /// approval at the engine's current time. Nothing is sent until
    /// [`Self::dispatch_slice`]. Neither step takes a clock: only inputs that
    /// also close expired hedge windows advance time, so the gate's clock never
    /// runs ahead of the engine's. Call [`Self::on_tick`] first to act later.
    pub fn prepare_slice(
        &mut self,
        symbol: &Symbol,
        intent: CarryIntent,
        qty: Qty,
        limit_price: Price,
    ) -> Result<PmPreparedSlice, PmExecError> {
        let now = self.now;
        let cap = self.slice_cap(symbol).ok_or(PmExecError::UnknownSymbol)?;
        let rule = self
            .universe
            .rule(symbol)
            .ok_or(PmExecError::UnknownSymbol)?;
        if self.fsm(symbol)?.phase().is_active() {
            return Err(PmExecError::SliceActive);
        }
        let (_, perp_mark) = self.mark(symbol)?;
        let qty = quantize_hedge_qty(qty, perp_mark, rule)?;
        let limit_price =
            quantize_maker_price(limit_price, rule.perp_tick_size, intent.perp_side())?;
        if qty > cap {
            return Err(PmExecError::SliceQtyLimit);
        }
        self.check_reducible(symbol, intent, qty)?;
        let notional_ticks = notional(limit_price, qty)
            .map_err(|_| PmExecError::Overflow)?
            .ticks();
        let projected = (intent == CarryIntent::OpenCarry).then_some((symbol, notional_ticks));
        let snap = self.snapshot(&self.marks, projected, now)?;
        let request = PmSliceRequest {
            symbol: symbol.clone(),
            intent: intent.risk_intent(),
            qty,
            notional_ticks,
            now,
        };
        let approval = self.gate.request_slice(request, &snap)?;
        Ok(PmPreparedSlice {
            approval,
            intent,
            limit_price,
        })
    }

    /// Spends the approval and rests the perp maker at the engine's current
    /// time. The gate refuses an `OpenCarry` approval outside `Normal` or from
    /// before the last halt. A refusal changes nothing but the approval.
    pub fn dispatch_slice(
        &mut self,
        prepared: PmPreparedSlice,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        let now = self.now;
        let symbol = prepared.symbol().clone();
        let qty = prepared.qty();
        let intent = prepared.intent;
        self.check_reducible(&symbol, intent, qty)?;
        let slice_id = SliceId::new(self.next_slice);
        let order = SliceOrder {
            slice_id,
            intent,
            symbol: symbol.clone(),
            target_qty: qty,
            limit_price: prepared.limit_price,
            sent_at: now,
        };
        let transition = self.fsm(&symbol)?.start(order)?;
        let next_slice = self
            .next_slice
            .checked_add(1)
            .ok_or(PmExecError::Overflow)?;
        self.gate.consume_for_dispatch(prepared.approval, now)?;
        self.next_slice = next_slice;
        self.commit(&symbol, &transition)?;
        self.record(&symbol, PmTraceAction::DispatchSlice);
        Ok(vec![PmExecAction::SubmitPerpMaker {
            slice_id,
            symbol,
            side: intent.perp_side(),
            qty,
            limit_price: prepared.limit_price,
            reduce_only: intent == CarryIntent::ReduceCarry,
        }])
    }

    pub fn on_perp_fill(
        &mut self,
        symbol: &Symbol,
        qty: Qty,
        price: Price,
        fee: Cash,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        let fsm = self.fsm(symbol)?;
        let transition = fsm.on_perp_fill(qty, now)?;
        let intent = fsm
            .phase()
            .intent()
            .ok_or(PmExecError::UnexpectedEvent(fsm.phase().tag()))?;
        self.ledger
            .apply_perp_fill(symbol, intent.perp_side(), qty, price, fee)?;
        self.step(symbol, &transition, PmTraceAction::PerpFill, now)
    }

    pub fn on_maker_canceled(
        &mut self,
        symbol: &Symbol,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        let transition = self.fsm(symbol)?.on_maker_canceled()?;
        self.step(symbol, &transition, PmTraceAction::MakerCanceled, now)
    }

    /// `filled` of zero records a missed IOC; `price` and `fee` are then unused.
    pub fn on_spot_ioc_report(
        &mut self,
        symbol: &Symbol,
        filled: Qty,
        price: Price,
        fee: Cash,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        let fsm = self.fsm(symbol)?;
        let transition = fsm.on_spot_ioc_report(filled, now)?;
        let intent = fsm
            .phase()
            .intent()
            .ok_or(PmExecError::UnexpectedEvent(fsm.phase().tag()))?;
        let missed = matches!(fsm.phase(), SlicePhase::AwaitingSpotHedge { ioc_requested, .. } if filled < *ioc_requested);
        if filled.ticks() > 0 {
            self.ledger
                .apply_spot_fill(symbol, intent.spot_side(), filled, price, fee)?;
        }
        let action = if missed {
            PmTraceAction::SpotHedgeMissed
        } else {
            PmTraceAction::SpotHedgeFilled
        };
        self.step(symbol, &transition, action, now)
    }

    pub fn on_flatten_fill(
        &mut self,
        symbol: &Symbol,
        qty: Qty,
        price: Price,
        fee: Cash,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        let fsm = self.fsm(symbol)?;
        let transition = fsm.on_flatten_fill(qty)?;
        let SlicePhase::AutoFlatteningPerp { side, .. } = fsm.phase() else {
            return Err(PmExecError::UnexpectedEvent(fsm.phase().tag()));
        };
        self.ledger
            .apply_perp_fill(symbol, *side, qty, price, fee)?;
        self.step(symbol, &transition, PmTraceAction::FlattenFill, now)
    }

    pub fn on_mark(
        &mut self,
        symbol: &Symbol,
        spot: Price,
        perp: Price,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        self.fsm(symbol)?;
        let mut marks = self.marks.clone();
        marks.insert(symbol.clone(), (spot, perp));
        self.snapshot(&marks, None, now)?;
        self.marks = marks;
        self.now = now;
        self.record(symbol, PmTraceAction::Mark);
        let mut actions = Vec::new();
        self.settle(&mut actions)?;
        Ok(actions)
    }

    /// Settles one funding interval on the symbol's short at its perp mark.
    pub fn on_funding(
        &mut self,
        symbol: &Symbol,
        rate: Ratio,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        self.fsm(symbol)?;
        let (_, perp) = self.mark(symbol)?;
        self.ledger.apply_funding(symbol, perp, rate)?;
        self.now = now;
        self.record(symbol, PmTraceAction::Funding);
        let mut actions = Vec::new();
        self.settle(&mut actions)?;
        Ok(actions)
    }

    /// Charges `hours` of interest on a negative USDT balance.
    pub fn on_interest_hours(
        &mut self,
        hours: u32,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        self.ledger.accrue_negative_usdt_interest(hours)?;
        self.now = now;
        self.record_all(PmTraceAction::Interest);
        let mut actions = Vec::new();
        self.settle(&mut actions)?;
        Ok(actions)
    }

    /// Advances the clock alone, closing any expired hedge window.
    pub fn on_tick(&mut self, now: Mono) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        self.now = now;
        self.record_all(PmTraceAction::Tick);
        let mut actions = Vec::new();
        self.settle(&mut actions)?;
        Ok(actions)
    }

    /// Heartbeat loss: cancel every resting order and halt.
    pub fn on_watchdog_timeout(&mut self, now: Mono) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        self.now = now;
        self.gate.latch_halt(PmHaltCause::ExternalWatchdog);
        let mut actions = Vec::new();
        self.cancel_all(&mut actions)?;
        self.record_all(PmTraceAction::Watchdog);
        self.settle(&mut actions)?;
        Ok(actions)
    }

    /// Clears a halt once the portfolio is safe and no perp delta is unhedged.
    /// The halt epoch stays, so approvals from before the halt stay void.
    pub fn operator_reset(&mut self, now: Mono) -> Result<(), PmExecError> {
        self.check_clock(now)?;
        if self
            .fsms
            .values()
            .any(|fsm| fsm.phase().unhedged_qty() != 0)
        {
            return Err(PmExecError::UnhedgedExposure);
        }
        let snap = self.snapshot(&self.marks, None, now)?;
        self.gate.operator_reset(&snap)?;
        self.now = now;
        self.last_snapshot = snap;
        self.record_all(PmTraceAction::OperatorReset);
        Ok(())
    }

    fn check_clock(&self, now: Mono) -> Result<(), PmExecError> {
        if now < self.now {
            return Err(PmExecError::ClockWentBackwards);
        }
        Ok(())
    }

    fn fsm(&self, symbol: &Symbol) -> Result<&PmSliceFsm, PmExecError> {
        self.fsms.get(symbol).ok_or(PmExecError::UnknownSymbol)
    }

    fn mark(&self, symbol: &Symbol) -> Result<(Price, Price), PmExecError> {
        self.marks
            .get(symbol)
            .copied()
            .ok_or(PmExecError::UnknownSymbol)
    }

    fn check_reducible(
        &self,
        symbol: &Symbol,
        intent: CarryIntent,
        qty: Qty,
    ) -> Result<(), PmExecError> {
        if intent == CarryIntent::OpenCarry {
            return Ok(());
        }
        let pos = self
            .ledger
            .state()
            .positions
            .get(symbol)
            .ok_or(PmExecError::UnknownSymbol)?;
        if qty > pos.spot_qty || qty > pos.perp_short_qty {
            return Err(PmExecError::InsufficientPosition);
        }
        Ok(())
    }

    fn commit(&mut self, symbol: &Symbol, transition: &Transition) -> Result<(), PmExecError> {
        self.fsms
            .get_mut(symbol)
            .ok_or(PmExecError::UnknownSymbol)?
            .commit(transition);
        Ok(())
    }

    /// Commits a transition whose ledger effect already applied, then settles.
    fn step(
        &mut self,
        symbol: &Symbol,
        transition: &Transition,
        action: PmTraceAction,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        self.now = now;
        self.commit(symbol, transition)?;
        self.record(symbol, action);
        let mut actions = Vec::new();
        self.direct(symbol, &transition.directive, &mut actions)?;
        self.settle(&mut actions)?;
        Ok(actions)
    }

    fn direct(
        &mut self,
        symbol: &Symbol,
        directive: &Directive,
        actions: &mut Vec<PmExecAction>,
    ) -> Result<(), PmExecError> {
        if *directive == Directive::None {
            return Ok(());
        }
        let phase = self.fsm(symbol)?.phase();
        let slice_id = phase
            .slice_id()
            .ok_or(PmExecError::UnexpectedEvent(phase.tag()))?;
        match directive {
            Directive::None => Ok(()),
            Directive::SpotIoc { side, qty } => {
                actions.push(PmExecAction::SubmitSpotIoc {
                    slice_id,
                    symbol: symbol.clone(),
                    side: *side,
                    qty: *qty,
                });
                Ok(())
            }
            Directive::AutoFlatten { side, qty, cause } => {
                self.auto_flatten(symbol, slice_id, *side, *qty, *cause, actions)
            }
        }
    }

    /// Latches the halt first, then spends a fresh `AutoFlattenPerp` approval
    /// under the new epoch, proving the close stays approvable while halted.
    fn auto_flatten(
        &mut self,
        symbol: &Symbol,
        slice_id: SliceId,
        side: Side,
        qty: Qty,
        cause: PmHaltCause,
        actions: &mut Vec<PmExecAction>,
    ) -> Result<(), PmExecError> {
        self.gate.latch_halt(cause);
        self.cancel_all(actions)?;
        let (_, perp) = self.mark(symbol)?;
        let notional_ticks = notional(perp, qty)
            .map_err(|_| PmExecError::Overflow)?
            .ticks();
        let snap = self.snapshot(&self.marks, None, self.now)?;
        let request = PmSliceRequest {
            symbol: symbol.clone(),
            intent: PmSliceIntent::AutoFlattenPerp,
            qty,
            notional_ticks,
            now: self.now,
        };
        let approval = self.gate.request_slice(request, &snap)?;
        self.gate.consume_for_dispatch(approval, self.now)?;
        self.record(symbol, PmTraceAction::AutoFlatten);
        actions.push(PmExecAction::SubmitPerpMarketAutoFlatten {
            slice_id,
            symbol: symbol.clone(),
            side,
            qty,
        });
        Ok(())
    }

    /// Sends `CancelAllOpen` and closes every resting maker.
    fn cancel_all(&mut self, actions: &mut Vec<PmExecAction>) -> Result<(), PmExecError> {
        actions.push(PmExecAction::CancelAllOpen);
        let symbols: Vec<Symbol> = self.fsms.keys().cloned().collect();
        for symbol in symbols {
            let transition = self.fsm(&symbol)?.on_cancel_all();
            self.commit(&symbol, &transition)?;
            self.record(&symbol, PmTraceAction::CancelAll);
        }
        Ok(())
    }

    /// Closes expired hedge windows, then shows the gate the new portfolio.
    fn settle(&mut self, actions: &mut Vec<PmExecAction>) -> Result<(), PmExecError> {
        let symbols: Vec<Symbol> = self.fsms.keys().cloned().collect();
        for symbol in symbols {
            if let Some(transition) = self.fsm(&symbol)?.on_tick(self.now) {
                self.commit(&symbol, &transition)?;
                self.direct(&symbol, &transition.directive, actions)?;
            }
        }
        self.observe(actions)
    }

    fn observe(&mut self, actions: &mut Vec<PmExecAction>) -> Result<(), PmExecError> {
        let snap = self.snapshot(&self.marks, None, self.now)?;
        let before = self.gate.mode();
        let mode = self.gate.observe_snapshot(&snap)?;
        self.last_snapshot = snap;
        if mode != before && mode != PmRiskMode::Normal {
            self.cancel_all(actions)?;
        }
        Ok(())
    }

    /// `projected` adds an opening slice's notional to its symbol's share.
    /// The share is perp short notional over total equity, the basis of the
    /// universe's per-symbol cap. Non-positive equity reports the worst share
    /// and buffer, which blocks every open.
    fn snapshot(
        &self,
        marks: &PmMarks,
        projected: Option<(&Symbol, i64)>,
        now: Mono,
    ) -> Result<PmPortfolioSnapshot, PmExecError> {
        let equity = self.ledger.total_equity(marks)?.0;
        let uni_mmr_bps = match self.ledger.uni_mmr(marks)? {
            PmMmr::NoMarginRequired => None,
            PmMmr::RatioBps(bps) => Some(bps),
        };
        let usdt_buffer_bps = if equity > 0 {
            self.ledger.usdt_buffer_bps(marks)?
        } else {
            i64::MIN
        };
        let share = |symbol: &Symbol, extra: i64| -> Result<u64, PmExecError> {
            let pos = self
                .ledger
                .state()
                .positions
                .get(symbol)
                .ok_or(PmExecError::UnknownSymbol)?;
            let (_, perp) = marks
                .get(symbol)
                .copied()
                .ok_or(PmExecError::UnknownSymbol)?;
            let short = i128::from(pos.perp_short_qty.ticks())
                .checked_mul(i128::from(perp.ticks()))
                .ok_or(PmExecError::Overflow)?
                / SCALE;
            share_bps(short + i128::from(extra), equity)
        };
        let symbol_notional_share_bps = match projected {
            Some((symbol, extra)) => share(symbol, extra)?,
            None => {
                let mut worst = 0;
                for symbol in self.fsms.keys() {
                    worst = worst.max(share(symbol, 0)?);
                }
                worst
            }
        };
        Ok(PmPortfolioSnapshot {
            equity_ticks: equity,
            uni_mmr_bps,
            usdt_buffer_bps,
            symbol_notional_share_bps,
            now,
        })
    }

    fn record(&mut self, symbol: &Symbol, action: PmTraceAction) {
        let phase = self.fsms.get(symbol).map(PmSliceFsm::phase);
        let event = PmTraceEvent {
            step: u64::try_from(self.trace.len()).unwrap_or(u64::MAX),
            symbol: symbol.as_str().to_owned(),
            action,
            phase: phase.map_or(PhaseTag::Idle, SlicePhase::tag),
            risk_mode: self.gate.mode().into(),
            halt_epoch: self.gate.halt_epoch().get(),
            unhedged_qty: phase.map_or(0, SlicePhase::unhedged_qty),
            retries_used: phase.map_or(0, SlicePhase::retries_used),
        };
        self.trace.push(event);
    }

    fn record_all(&mut self, action: PmTraceAction) {
        let symbols: Vec<Symbol> = self.fsms.keys().cloned().collect();
        for symbol in &symbols {
            self.record(symbol, action);
        }
    }
}

/// `ceil(notional * 10_000 / equity)`, or `u64::MAX` for non-positive equity.
fn share_bps(notional: i128, equity: i64) -> Result<u64, PmExecError> {
    if equity <= 0 {
        return Ok(u64::MAX);
    }
    let equity = i128::from(equity);
    let scaled = notional.checked_mul(BPS).ok_or(PmExecError::Overflow)?;
    let bps = scaled / equity + i128::from(scaled % equity != 0);
    u64::try_from(bps.max(0)).map_err(|_| PmExecError::Overflow)
}
