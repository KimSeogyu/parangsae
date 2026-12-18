//! Binds the per-symbol slice FSMs to the PM risk gate, ledger, and universe.
//!
//! The engine is the only writer of its ledger and gate. Every venue, market,
//! and clock input takes an injected `Mono`, applies at most one ledger
//! effect, commits the FSM phase, closes any expired hedge window, and then
//! shows the gate a fresh portfolio snapshot. Preparing and dispatching a
//! slice take no clock; they act at the time of the last input. Any escalation out of `Normal` sends `CancelAllOpen`.
//! The trace grows by one record per symbol touched until drained via `drain_trace`.

use std::collections::BTreeMap;

use parangsae_core::pm_universe::{quantize_hedge_qty, quantize_maker_price, PmUniverse};
use parangsae_core::{notional, Price, Qty, Ratio, Side, Symbol, SCALE};
use parangsae_risk::pm_gate::{
    PmApprovedSlice, PmHaltCause, PmPortfolioSnapshot, PmRiskError, PmRiskGate, PmRiskMode,
    PmSliceIntent, PmSliceRequest,
};
use parangsae_risk::HaltEpoch;
use parangsae_sim::pm_carry::{PmCarryLedger, PmInterestBasis, PmMarks, PmMmr};
use parangsae_sim::Cash;

use super::fsm::{Directive, PmSliceFsm, SliceOrder, SlicePhase, Transition};
use super::types::{
    CarryIntent, HedgePolicy, PhaseTag, PmExecAction, PmExecError, PmTraceAction, PmTraceEvent,
    SliceId,
};
use crate::{Mono, BPS};

struct AutoFlattenParams {
    slice_id: SliceId,
    side: Side,
    qty: Qty,
    cause: PmHaltCause,
}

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
    um_free_threshold: Cash,
    interest_basis: PmInterestBasis,
    trace: Vec<PmTraceEvent>,
    next_trace_step: u64,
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
            um_free_threshold: Cash(0),
            interest_basis: PmInterestBasis::RealizedWalletOnly,
            trace: Vec::new(),
            next_trace_step: 0,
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

    /// Configures the USD-M interest-free band and interest basis used by
    /// [`Self::on_interest_hours`], matching `PmCostModel`.
    pub fn with_interest_policy(
        mut self,
        um_free_threshold: Cash,
        interest_basis: PmInterestBasis,
    ) -> Result<Self, PmExecError> {
        if um_free_threshold.0 < 0 {
            return Err(PmExecError::InvalidConfig);
        }
        self.um_free_threshold = um_free_threshold;
        self.interest_basis = interest_basis;
        Ok(self)
    }

    pub const fn um_free_threshold(&self) -> Cash {
        self.um_free_threshold
    }
    pub const fn interest_basis(&self) -> PmInterestBasis {
        self.interest_basis
    }

    /// Updates a known symbol's per-slice quantity cap dynamically (for example
    /// as live equity or mark price moves). Rejects non-positive caps or
    /// unknown symbols without mutating state.
    pub fn set_slice_cap(&mut self, symbol: &Symbol, cap: Qty) -> Result<(), PmExecError> {
        if cap.ticks() <= 0 {
            return Err(PmExecError::InvalidConfig);
        }
        let slot = self
            .slice_caps
            .get_mut(symbol)
            .ok_or(PmExecError::UnknownSymbol)?;
        *slot = cap;
        Ok(())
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
    pub fn drain_trace(&mut self) -> Vec<PmTraceEvent> {
        std::mem::take(&mut self.trace)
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
        self.record(symbol, PmTraceAction::PrepareSlice);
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

    /// Settles one tokenized-equity special-dividend event with withholding tax asymmetry.
    pub fn on_special_dividend(
        &mut self,
        symbol: &Symbol,
        rate: Ratio,
        dividend_withholding_bps: u32,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        self.fsm(symbol)?;
        let (_, perp) = self.mark(symbol)?;
        self.ledger
            .apply_special_dividend(symbol, perp, rate, dividend_withholding_bps)?;
        self.now = now;
        self.record(symbol, PmTraceAction::Funding);
        let mut actions = Vec::new();
        self.settle(&mut actions)?;
        Ok(actions)
    }

    /// Charges `hours` of sub-wallet borrow interest using the configured
    /// `um_free_threshold` and `interest_basis`, sweeping free USDT between CM
    /// and UM (Binance PM Auto-Repay) after the hour's accrual so deficits
    /// carried during the hour honestly pay borrow interest before the sweep.
    pub fn on_interest_hours(
        &mut self,
        hours: u32,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        if hours == 0 {
            self.ledger.auto_repay_subwallets()?;
        } else {
            self.ledger.accrue_subwallet_interest(
                1,
                &self.marks,
                self.um_free_threshold,
                self.interest_basis,
            )?;
            self.ledger.auto_repay_subwallets()?;
            if hours > 1 {
                self.ledger.accrue_subwallet_interest(
                    hours - 1,
                    &self.marks,
                    self.um_free_threshold,
                    self.interest_basis,
                )?;
            }
        }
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

    /// Latches `cause` on the risk gate (bumping `HaltEpoch`), cancels every
    /// resting maker across all symbols, and settles expired hedge windows.
    pub fn latch_halt(
        &mut self,
        cause: PmHaltCause,
        now: Mono,
    ) -> Result<Vec<PmExecAction>, PmExecError> {
        self.check_clock(now)?;
        self.now = now;
        self.gate.latch_halt(cause);
        let mut actions = Vec::new();
        self.cancel_all(&mut actions)?;
        if cause == PmHaltCause::ExternalWatchdog {
            self.record_all(PmTraceAction::Watchdog);
        }
        self.settle(&mut actions)?;
        Ok(actions)
    }

    /// Heartbeat loss: cancel every resting order and halt.
    pub fn on_watchdog_timeout(&mut self, now: Mono) -> Result<Vec<PmExecAction>, PmExecError> {
        self.latch_halt(PmHaltCause::ExternalWatchdog, now)
    }

    /// Clears a halt once the portfolio is safe, no perp delta is unhedged,
    /// and no maker order rests on the book. Resets terminal phases back to
    /// `Idle`. The halt epoch stays, so approvals from before the halt stay void.
    pub fn operator_reset(&mut self, now: Mono) -> Result<(), PmExecError> {
        self.check_clock(now)?;
        if self
            .fsms
            .values()
            .any(|fsm| fsm.phase().unhedged_qty() != 0)
        {
            return Err(PmExecError::UnhedgedExposure);
        }
        if self.fsms.values().any(|fsm| fsm.phase().has_open_maker()) {
            return Err(PmExecError::Risk(PmRiskError::ResetUnsafe));
        }
        let snap = self.snapshot(&self.marks, None, now)?;
        self.gate.operator_reset(&snap)?;
        self.now = now;
        self.last_snapshot = snap;
        for fsm in self.fsms.values_mut() {
            fsm.reset_to_idle();
        }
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
        let mut actions = Vec::new();
        self.commit_and_direct(symbol, transition, Some(action), &mut actions)?;
        self.settle(&mut actions)?;
        Ok(actions)
    }

    fn commit_and_direct(
        &mut self,
        symbol: &Symbol,
        transition: &Transition,
        action: Option<PmTraceAction>,
        actions: &mut Vec<PmExecAction>,
    ) -> Result<(), PmExecError> {
        match transition.directive {
            Directive::AutoFlatten { side, qty, cause } => {
                let slice_id = transition
                    .next
                    .slice_id()
                    .ok_or(PmExecError::UnexpectedEvent(transition.next.tag()))?;
                self.auto_flatten(
                    symbol,
                    transition,
                    AutoFlattenParams {
                        slice_id,
                        side,
                        qty,
                        cause,
                    },
                    actions,
                )
            }
            Directive::SpotIoc { side, qty } => {
                self.commit(symbol, transition)?;
                if let Some(action) = action {
                    self.record(symbol, action);
                }
                let phase = self.fsm(symbol)?.phase();
                let slice_id = phase
                    .slice_id()
                    .ok_or(PmExecError::UnexpectedEvent(phase.tag()))?;
                actions.push(PmExecAction::SubmitSpotIoc {
                    slice_id,
                    symbol: symbol.clone(),
                    side,
                    qty,
                });
                Ok(())
            }
            Directive::None => {
                self.commit(symbol, transition)?;
                if let Some(action) = action {
                    self.record(symbol, action);
                }
                Ok(())
            }
        }
    }

    /// Latches the halt before committing `AutoFlatteningPerp` so the engine
    /// and trace never expose an unhalted auto-flatten state, then cancels all
    /// resting orders and spends a fresh `AutoFlattenPerp` approval.
    fn auto_flatten(
        &mut self,
        symbol: &Symbol,
        transition: &Transition,
        params: AutoFlattenParams,
        actions: &mut Vec<PmExecAction>,
    ) -> Result<(), PmExecError> {
        let (_, perp) = self.mark(symbol)?;
        let notional_ticks = notional(perp, params.qty)
            .map_err(|_| PmExecError::Overflow)?
            .ticks();
        let snap = self.snapshot(&self.marks, None, self.now)?;
        self.gate.latch_halt(params.cause);
        self.commit(symbol, transition)?;
        self.cancel_all(actions)?;
        let request = PmSliceRequest {
            symbol: symbol.clone(),
            intent: PmSliceIntent::AutoFlattenPerp,
            qty: params.qty,
            notional_ticks,
            now: self.now,
        };
        let approval = self.gate.request_slice(request, &snap)?;
        self.gate.consume_for_dispatch(approval, self.now)?;
        self.record(symbol, PmTraceAction::AutoFlatten);
        actions.push(PmExecAction::SubmitPerpMarketAutoFlatten {
            slice_id: params.slice_id,
            symbol: symbol.clone(),
            side: params.side,
            qty: params.qty,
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
                self.commit_and_direct(&symbol, &transition, None, actions)?;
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
        let step = self.next_trace_step;
        self.next_trace_step = self.next_trace_step.saturating_add(1);
        let event = PmTraceEvent {
            step,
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

#[cfg(test)]
mod tests {
    use super::*;
    use crate::pm_carry::types::RiskModeTag;
    use parangsae_core::pm_universe::PmSymbolRule;
    use parangsae_risk::pm_gate::PmRiskLimits;
    use parangsae_sim::pm_carry::{PmFeeSchedule, PmSymbolSpec};
    use parangsae_sim::FeeBps;

    const SCALE_I64: i64 = 100_000_000;
    const BTC_PRICE: i64 = 50_000;

    fn btc() -> Symbol {
        Symbol::new("BTCUSDT").unwrap()
    }
    fn usdt(whole: i64) -> i64 {
        whole * SCALE_I64
    }
    fn price(whole: i64) -> Price {
        Price::from_ticks(usdt(whole)).unwrap()
    }
    fn milli(n: i64) -> Qty {
        Qty::from_ticks(n * 100_000).unwrap()
    }
    fn at(ms: u64) -> Mono {
        Mono::from_micros(ms * 1_000)
    }

    fn test_engine() -> PmCarryEngine {
        let defaults = PmUniverse::default_large_cap_whitelist().unwrap();
        let rule: PmSymbolRule = defaults.rule(&btc()).unwrap().clone();
        let spec = PmSymbolSpec {
            symbol: btc(),
            collateral_ratio_bps: rule.collateral_ratio_bps,
            maint_margin_bps: rule.maint_margin_bps,
        };
        let fees = PmFeeSchedule {
            spot_taker_bps: FeeBps(0),
            perp_maker_bps: FeeBps(0),
            perp_taker_bps: FeeBps(0),
            negative_usdt_hourly_rate: Ratio::from_ticks(500),
        };
        let limits = PmRiskLimits {
            uni_mmr_delever_bps: 25_000,
            uni_mmr_emergency_bps: 18_000,
            drawdown_delever_bps: 400,
            drawdown_emergency_bps: 600,
            max_symbol_weight_bps: 4_000,
            min_usdt_buffer_bps: 1_000,
            max_slice_notional_ticks: usdt(2_500),
        };
        let ledger =
            PmCarryLedger::new(Cash(usdt(20_000)), BTreeMap::from([(btc(), spec)]), fees).unwrap();
        let gate = PmRiskGate::new(limits, usdt(20_000)).unwrap();
        let marks: PmMarks = BTreeMap::from([(btc(), (price(BTC_PRICE), price(BTC_PRICE)))]);
        PmCarryEngine::new(
            HedgePolicy::default(),
            BTreeMap::from([(btc(), milli(40))]),
            ledger,
            gate,
            PmUniverse::new([rule]).unwrap(),
            marks,
            at(0),
        )
        .unwrap()
    }

    #[test]
    fn prepare_slice_emits_trace_record_before_dispatch() {
        let mut engine = test_engine();
        let prepared = engine
            .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), price(BTC_PRICE))
            .unwrap();
        engine.dispatch_slice(prepared).unwrap();
        let actions: Vec<PmTraceAction> = engine.trace().iter().map(|e| e.action).collect();
        assert_eq!(
            actions,
            vec![PmTraceAction::PrepareSlice, PmTraceAction::DispatchSlice]
        );
        assert_eq!(engine.trace()[0].phase, PhaseTag::Idle);
        assert_eq!(engine.trace()[1].phase, PhaseTag::PerpMakerWorking);
    }

    #[test]
    fn retry_exhaustion_never_emits_unhalted_auto_flatten_trace_record() {
        let mut engine = test_engine();
        let px = price(BTC_PRICE);
        let prepared = engine
            .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), px)
            .unwrap();
        engine.dispatch_slice(prepared).unwrap();
        engine
            .on_perp_fill(&btc(), milli(40), px, Cash(0), at(1_000))
            .unwrap();
        let zero = Qty::from_ticks(0).unwrap();
        for ms in [1_100, 1_200, 1_300, 1_400] {
            engine
                .on_spot_ioc_report(&btc(), zero, px, Cash(0), at(ms))
                .unwrap();
        }
        assert!(
            engine
                .trace()
                .iter()
                .any(|e| e.phase == PhaseTag::AutoFlatteningPerp),
            "expected AutoFlatteningPerp trace event"
        );
        for event in engine.trace() {
            if event.phase == PhaseTag::AutoFlatteningPerp {
                assert_eq!(
                    event.risk_mode,
                    RiskModeTag::Halted,
                    "AutoFlatteningPerp emitted while unhalted at step {}",
                    event.step
                );
                assert!(
                    event.halt_epoch > 0,
                    "AutoFlatteningPerp emitted with halt_epoch 0 at step {}",
                    event.step
                );
            }
        }
    }

    #[test]
    fn operator_reset_returns_flattened_fsm_to_idle_and_blocks_open_maker() {
        let mut engine = test_engine();
        let px = price(BTC_PRICE);
        // Open and hedge a full slice so a ReduceCarry maker can later rest under Halted.
        let open = engine
            .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), px)
            .unwrap();
        engine.dispatch_slice(open).unwrap();
        engine
            .on_perp_fill(&btc(), milli(40), px, Cash(0), at(10))
            .unwrap();
        engine
            .on_spot_ioc_report(&btc(), milli(40), px, Cash(0), at(20))
            .unwrap();

        // Exhaust a second open slice to reach FlattenedAndHalted.
        let open2 = engine
            .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), px)
            .unwrap();
        engine.dispatch_slice(open2).unwrap();
        engine
            .on_perp_fill(&btc(), milli(40), px, Cash(0), at(100))
            .unwrap();
        let zero = Qty::from_ticks(0).unwrap();
        for ms in [110, 120, 130, 140] {
            engine
                .on_spot_ioc_report(&btc(), zero, px, Cash(0), at(ms))
                .unwrap();
        }
        engine
            .on_flatten_fill(&btc(), milli(40), px, Cash(0), at(150))
            .unwrap();
        assert_eq!(
            engine.phase(&btc()).unwrap().tag(),
            PhaseTag::FlattenedAndHalted
        );

        // Operator reset transitions FlattenedAndHalted -> Idle.
        engine.operator_reset(at(160)).unwrap();
        assert_eq!(engine.risk_mode(), PmRiskMode::Normal);
        assert_eq!(engine.phase(&btc()).unwrap().tag(), PhaseTag::Idle);
        let reset_rec = engine.trace().last().unwrap();
        assert_eq!(reset_rec.action, PmTraceAction::OperatorReset);
        assert_eq!(reset_rec.phase, PhaseTag::Idle);
        assert_eq!(reset_rec.risk_mode, RiskModeTag::Normal);

        // Watchdog halt followed by a ReduceCarry resting maker must refuse operator_reset.
        engine.on_watchdog_timeout(at(200)).unwrap();
        let reduce = engine
            .prepare_slice(&btc(), CarryIntent::ReduceCarry, milli(40), px)
            .unwrap();
        engine.dispatch_slice(reduce).unwrap();
        assert_eq!(
            engine.phase(&btc()).unwrap().tag(),
            PhaseTag::PerpMakerWorking
        );
        assert_eq!(
            engine.operator_reset(at(210)),
            Err(PmExecError::Risk(PmRiskError::ResetUnsafe))
        );
        assert!(matches!(engine.risk_mode(), PmRiskMode::Halted(_)));

        // Once the resting maker is canceled, operator_reset succeeds and returns to Idle.
        engine.on_maker_canceled(&btc(), at(220)).unwrap();
        engine.operator_reset(at(230)).unwrap();
        assert_eq!(engine.risk_mode(), PmRiskMode::Normal);
        assert_eq!(engine.phase(&btc()).unwrap().tag(), PhaseTag::Idle);
    }

    #[test]
    fn latch_halt_cancels_resting_makers_and_preserves_first_cause() {
        let mut engine = test_engine();
        let px = price(BTC_PRICE);
        let prepared = engine
            .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), px)
            .unwrap();
        engine.dispatch_slice(prepared).unwrap();

        let actions = engine
            .latch_halt(PmHaltCause::ReconciliationMismatch, at(50))
            .unwrap();
        assert_eq!(actions, vec![PmExecAction::CancelAllOpen]);
        assert_eq!(
            engine.risk_mode(),
            PmRiskMode::Halted(PmHaltCause::ReconciliationMismatch)
        );
        assert_eq!(engine.halt_epoch().get(), 1);
        assert_eq!(engine.now(), at(50));
        assert_eq!(engine.phase(&btc()).unwrap().tag(), PhaseTag::Canceled);
        let last = engine.trace().last().unwrap();
        assert_eq!(last.action, PmTraceAction::CancelAll);
        assert_eq!(last.risk_mode, RiskModeTag::Halted);
        assert_eq!(last.halt_epoch, 1);

        // Backwards clock is rejected without bumping halt epoch.
        assert_eq!(
            engine.latch_halt(PmHaltCause::ManualKill, at(40)),
            Err(PmExecError::ClockWentBackwards)
        );
        assert_eq!(engine.halt_epoch().get(), 1);

        // Subsequent watchdog halt bumps epoch while preserving original cause.
        let second = engine.on_watchdog_timeout(at(60)).unwrap();
        assert_eq!(second, vec![PmExecAction::CancelAllOpen]);
        assert_eq!(
            engine.risk_mode(),
            PmRiskMode::Halted(PmHaltCause::ReconciliationMismatch)
        );
        assert_eq!(engine.halt_epoch().get(), 2);

        engine.operator_reset(at(70)).unwrap();
        assert_eq!(engine.risk_mode(), PmRiskMode::Normal);
        assert_eq!(engine.halt_epoch().get(), 2);
    }

    #[test]
    fn with_interest_policy_and_set_slice_cap_validate_and_apply() {
        let engine = test_engine();
        assert_eq!(
            engine
                .with_interest_policy(Cash(-1), PmInterestBasis::RealizedWalletOnly)
                .unwrap_err(),
            PmExecError::InvalidConfig
        );

        let mut engine = test_engine()
            .with_interest_policy(Cash(usdt(1_000)), PmInterestBasis::IncludeUnrealizedUmPnl)
            .unwrap();
        assert_eq!(engine.um_free_threshold(), Cash(usdt(1_000)));
        assert_eq!(
            engine.interest_basis(),
            PmInterestBasis::IncludeUnrealizedUmPnl
        );
        assert_eq!(
            engine.set_slice_cap(&btc(), Qty::from_ticks(0).unwrap()),
            Err(PmExecError::InvalidConfig)
        );
        assert_eq!(
            engine.set_slice_cap(&Symbol::new("ETHUSDT").unwrap(), milli(10)),
            Err(PmExecError::UnknownSymbol)
        );
        engine.set_slice_cap(&btc(), milli(80)).unwrap();
        assert_eq!(engine.slice_cap(&btc()), Some(milli(80)));
    }

    #[test]
    fn drain_trace_empties_buffer_and_preserves_monotonic_steps() {
        let mut engine = test_engine();
        let px = price(BTC_PRICE);
        let prepared = engine
            .prepare_slice(&btc(), CarryIntent::OpenCarry, milli(40), px)
            .unwrap();
        engine.dispatch_slice(prepared).unwrap();

        let first = engine.drain_trace();
        assert_eq!(first.len(), 2);
        assert_eq!(first[0].step, 0);
        assert_eq!(first[1].step, 1);
        assert!(engine.trace().is_empty());
        assert!(engine.drain_trace().is_empty());

        engine.on_tick(at(1_000)).unwrap();
        let second = engine.drain_trace();
        assert_eq!(second.len(), 1);
        assert_eq!(second[0].step, 2);
        assert_eq!(second[0].action, PmTraceAction::Tick);
        assert!(engine.trace().is_empty());
    }
}
