//! Per-symbol two-leg slice state machine.
//!
//! Every transition is a pure function of the current phase and one event.
//! It returns the next phase and at most one [`Directive`]. The engine applies
//! the ledger effect first and commits the phase only when that succeeds.
//!
//! One spot IOC is in flight at a time. A perp fill that lands while an IOC
//! is in flight raises the hedge target; the next IOC covers it once the
//! in-flight report arrives. An IOC that fills its whole request is progress,
//! not a retry: what queued behind it starts a new episode with a fresh window
//! and fresh retries. An IOC that misses any part spends one retry.

use parangsae_core::{Price, Qty, Side, Symbol};
use parangsae_risk::pm_gate::PmHaltCause;

use super::types::{CarryIntent, HedgePolicy, PhaseTag, PmExecError, SliceId};
use crate::Mono;

/// The perp maker order a slice rests on the book.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SliceOrder {
    pub slice_id: SliceId,
    pub intent: CarryIntent,
    pub symbol: Symbol,
    pub target_qty: Qty,
    pub limit_price: Price,
    pub sent_at: Mono,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum SlicePhase {
    Idle,
    /// The maker rests. Every perp quantity filled so far is hedged.
    PerpMakerWorking {
        order: SliceOrder,
        filled_perp_qty: Qty,
    },
    /// Some perp fill is not yet matched by spot. Always `hedged < target`.
    AwaitingSpotHedge {
        order: SliceOrder,
        /// False once the maker filled in full or was canceled.
        maker_open: bool,
        /// Perp quantity filled so far, which spot must match.
        target_hedge_qty: Qty,
        hedged_spot_qty: Qty,
        /// Requested quantity of the spot IOC awaiting its report. Exactly
        /// one IOC is in flight in this phase.
        ioc_requested: Qty,
        retries_used: u8,
        /// Fill time of the oldest perp quantity not yet hedged. The hedge
        /// window runs from here.
        first_fill_at: Mono,
        /// Fill time of the oldest perp quantity that arrived while the IOC
        /// was in flight, and so is not covered by it.
        queued_since: Option<Mono>,
        last_attempt_at: Mono,
    },
    /// A market order is closing the unhedged perp delta.
    AutoFlatteningPerp {
        slice_id: SliceId,
        symbol: Symbol,
        side: Side,
        /// Perp quantity the auto-close has still to fill.
        unhedged_qty: Qty,
        cause: PmHaltCause,
    },
    Completed,
    Canceled,
    FlattenedAndHalted {
        cause: PmHaltCause,
    },
}

impl SlicePhase {
    pub const fn tag(&self) -> PhaseTag {
        match self {
            Self::Idle => PhaseTag::Idle,
            Self::PerpMakerWorking { .. } => PhaseTag::PerpMakerWorking,
            Self::AwaitingSpotHedge { .. } => PhaseTag::AwaitingSpotHedge,
            Self::AutoFlatteningPerp { .. } => PhaseTag::AutoFlatteningPerp,
            Self::Completed => PhaseTag::Completed,
            Self::Canceled => PhaseTag::Canceled,
            Self::FlattenedAndHalted { .. } => PhaseTag::FlattenedAndHalted,
        }
    }

    /// A new slice may start only when this is false.
    pub const fn is_active(&self) -> bool {
        matches!(
            self,
            Self::PerpMakerWorking { .. }
                | Self::AwaitingSpotHedge { .. }
                | Self::AutoFlatteningPerp { .. }
        )
    }

    /// True while a perp maker order still rests on the book.
    pub const fn has_open_maker(&self) -> bool {
        match self {
            Self::PerpMakerWorking { .. } => true,
            Self::AwaitingSpotHedge { maker_open, .. } => *maker_open,
            _ => false,
        }
    }

    /// Perp lots not matched by spot.
    pub fn unhedged_qty(&self) -> i64 {
        match self {
            Self::AwaitingSpotHedge {
                target_hedge_qty,
                hedged_spot_qty,
                ..
            } => target_hedge_qty.ticks() - hedged_spot_qty.ticks(),
            Self::AutoFlatteningPerp { unhedged_qty, .. } => unhedged_qty.ticks(),
            _ => 0,
        }
    }

    pub const fn retries_used(&self) -> u8 {
        match self {
            Self::AwaitingSpotHedge { retries_used, .. } => *retries_used,
            _ => 0,
        }
    }

    /// The slice intent, while a maker-driven phase is active.
    pub const fn intent(&self) -> Option<CarryIntent> {
        match self {
            Self::PerpMakerWorking { order, .. } | Self::AwaitingSpotHedge { order, .. } => {
                Some(order.intent)
            }
            _ => None,
        }
    }

    pub const fn slice_id(&self) -> Option<SliceId> {
        match self {
            Self::PerpMakerWorking { order, .. } | Self::AwaitingSpotHedge { order, .. } => {
                Some(order.slice_id)
            }
            Self::AutoFlatteningPerp { slice_id, .. } => Some(*slice_id),
            _ => None,
        }
    }
}

/// What the engine must do after committing a transition.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Directive {
    None,
    SpotIoc {
        side: Side,
        qty: Qty,
    },
    AutoFlatten {
        side: Side,
        qty: Qty,
        cause: PmHaltCause,
    },
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Transition {
    pub next: SlicePhase,
    pub directive: Directive,
}

impl Transition {
    const fn quiet(next: SlicePhase) -> Self {
        Self {
            next,
            directive: Directive::None,
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct PmSliceFsm {
    phase: SlicePhase,
    policy: HedgePolicy,
}

impl PmSliceFsm {
    pub const fn new(policy: HedgePolicy) -> Self {
        Self {
            phase: SlicePhase::Idle,
            policy,
        }
    }

    pub const fn phase(&self) -> &SlicePhase {
        &self.phase
    }

    pub fn commit(&mut self, transition: &Transition) {
        self.phase = transition.next.clone();
    }

    /// Resets a non-active terminal phase (`Completed`, `Canceled`,
    /// `FlattenedAndHalted`) back to `Idle` after an operator reset.
    pub fn reset_to_idle(&mut self) {
        if !self.phase.is_active() {
            self.phase = SlicePhase::Idle;
        }
    }

    fn unexpected<T>(&self) -> Result<T, PmExecError> {
        Err(PmExecError::UnexpectedEvent(self.phase.tag()))
    }

    pub fn start(&self, order: SliceOrder) -> Result<Transition, PmExecError> {
        if self.phase.is_active() {
            return Err(PmExecError::SliceActive);
        }
        if order.target_qty.ticks() <= 0 {
            return Err(PmExecError::ZeroQuantity);
        }
        Ok(Transition::quiet(SlicePhase::PerpMakerWorking {
            order,
            filled_perp_qty: qty(0)?,
        }))
    }

    /// A perp maker fill. The first fill of a hedge episode sends a spot IOC
    /// at once; a later one waits for the in-flight IOC report.
    pub fn on_perp_fill(&self, fill: Qty, now: Mono) -> Result<Transition, PmExecError> {
        positive(fill)?;
        match &self.phase {
            SlicePhase::PerpMakerWorking {
                order,
                filled_perp_qty,
            } => {
                let target = add(*filled_perp_qty, fill)?;
                if target > order.target_qty {
                    return Err(PmExecError::OverFill);
                }
                Ok(Transition {
                    next: SlicePhase::AwaitingSpotHedge {
                        order: order.clone(),
                        maker_open: target < order.target_qty,
                        target_hedge_qty: target,
                        hedged_spot_qty: *filled_perp_qty,
                        ioc_requested: fill,
                        retries_used: 0,
                        first_fill_at: now,
                        queued_since: None,
                        last_attempt_at: now,
                    },
                    directive: Directive::SpotIoc {
                        side: order.intent.spot_side(),
                        qty: fill,
                    },
                })
            }
            SlicePhase::AwaitingSpotHedge {
                order,
                maker_open: true,
                target_hedge_qty,
                ..
            } => {
                let target = add(*target_hedge_qty, fill)?;
                if target > order.target_qty {
                    return Err(PmExecError::OverFill);
                }
                let full = target == order.target_qty;
                let mut next = self.phase.clone();
                if let SlicePhase::AwaitingSpotHedge {
                    maker_open,
                    target_hedge_qty,
                    queued_since,
                    ..
                } = &mut next
                {
                    *maker_open = !full;
                    *target_hedge_qty = target;
                    *queued_since = Some(queued_since.unwrap_or(now));
                }
                Ok(Transition::quiet(next))
            }
            _ => self.unexpected(),
        }
    }

    /// The venue confirmed the maker is gone.
    pub fn on_maker_canceled(&self) -> Result<Transition, PmExecError> {
        self.close_maker().map_or_else(|| self.unexpected(), Ok)
    }

    /// `CancelAllOpen` was sent. A phase without a resting maker is unchanged.
    pub fn on_cancel_all(&self) -> Transition {
        self.close_maker()
            .unwrap_or_else(|| Transition::quiet(self.phase.clone()))
    }

    fn close_maker(&self) -> Option<Transition> {
        match &self.phase {
            SlicePhase::PerpMakerWorking {
                filled_perp_qty, ..
            } if filled_perp_qty.ticks() == 0 => Some(Transition::quiet(SlicePhase::Canceled)),
            SlicePhase::PerpMakerWorking { .. } => Some(Transition::quiet(SlicePhase::Completed)),
            SlicePhase::AwaitingSpotHedge {
                maker_open: true, ..
            } => {
                let mut next = self.phase.clone();
                if let SlicePhase::AwaitingSpotHedge { maker_open, .. } = &mut next {
                    *maker_open = false;
                }
                Some(Transition::quiet(next))
            }
            _ => None,
        }
    }

    /// The report for the in-flight spot IOC. A zero `filled` is a reject,
    /// an expiry with no fill, or a transport failure.
    pub fn on_spot_ioc_report(&self, filled: Qty, now: Mono) -> Result<Transition, PmExecError> {
        let SlicePhase::AwaitingSpotHedge {
            order,
            maker_open,
            target_hedge_qty,
            hedged_spot_qty,
            ioc_requested: requested,
            retries_used,
            first_fill_at,
            queued_since,
            ..
        } = &self.phase
        else {
            return self.unexpected();
        };
        if filled.ticks() < 0 || filled > *requested {
            return Err(PmExecError::OverFill);
        }
        let hedged = add(*hedged_spot_qty, filled)?;
        let remaining = sub(*target_hedge_qty, hedged)?;
        if remaining.ticks() == 0 {
            let next = if *maker_open {
                SlicePhase::PerpMakerWorking {
                    order: order.clone(),
                    filled_perp_qty: *target_hedge_qty,
                }
            } else {
                SlicePhase::Completed
            };
            return Ok(Transition::quiet(next));
        }
        let missed = filled < *requested;
        if missed
            && (*retries_used >= self.policy.max_hedge_retries || self.expired(*first_fill_at, now))
        {
            return Ok(auto_flatten(order, remaining));
        }
        // A full fill hedged every quantity it covered. What is left arrived
        // later, so it opens a new episode with its own clock and retries.
        let (retries, oldest) = if missed {
            (retries_used.saturating_add(1), *first_fill_at)
        } else {
            (0, queued_since.unwrap_or(now))
        };
        Ok(Transition {
            next: SlicePhase::AwaitingSpotHedge {
                order: order.clone(),
                maker_open: *maker_open,
                target_hedge_qty: *target_hedge_qty,
                hedged_spot_qty: hedged,
                ioc_requested: remaining,
                retries_used: retries,
                first_fill_at: oldest,
                queued_since: None,
                last_attempt_at: now,
            },
            directive: Directive::SpotIoc {
                side: order.intent.spot_side(),
                qty: remaining,
            },
        })
    }

    /// Closes the hedge window. `None` when nothing changes.
    pub fn on_tick(&self, now: Mono) -> Option<Transition> {
        match &self.phase {
            SlicePhase::AwaitingSpotHedge {
                order,
                target_hedge_qty,
                hedged_spot_qty,
                first_fill_at,
                ..
            } if self.expired(*first_fill_at, now) => {
                let remaining = sub(*target_hedge_qty, *hedged_spot_qty).ok()?;
                Some(auto_flatten(order, remaining))
            }
            _ => None,
        }
    }

    /// A fill of the auto-close market order.
    pub fn on_flatten_fill(&self, fill: Qty) -> Result<Transition, PmExecError> {
        positive(fill)?;
        let SlicePhase::AutoFlatteningPerp {
            slice_id,
            symbol,
            side,
            unhedged_qty,
            cause,
        } = &self.phase
        else {
            return self.unexpected();
        };
        if fill > *unhedged_qty {
            return Err(PmExecError::OverFill);
        }
        let left = sub(*unhedged_qty, fill)?;
        let next = if left.ticks() == 0 {
            SlicePhase::FlattenedAndHalted { cause: *cause }
        } else {
            SlicePhase::AutoFlatteningPerp {
                slice_id: *slice_id,
                symbol: symbol.clone(),
                side: *side,
                unhedged_qty: left,
                cause: *cause,
            }
        };
        Ok(Transition::quiet(next))
    }

    fn expired(&self, first_fill_at: Mono, now: Mono) -> bool {
        now.micros().saturating_sub(first_fill_at.micros()) > self.policy.hedge_retry_window_us
    }
}

fn auto_flatten(order: &SliceOrder, unhedged: Qty) -> Transition {
    let side = order.intent.flatten_side();
    let cause = PmHaltCause::HedgeRetryExhausted;
    Transition {
        next: SlicePhase::AutoFlatteningPerp {
            slice_id: order.slice_id,
            symbol: order.symbol.clone(),
            side,
            unhedged_qty: unhedged,
            cause,
        },
        directive: Directive::AutoFlatten {
            side,
            qty: unhedged,
            cause,
        },
    }
}

fn positive(value: Qty) -> Result<(), PmExecError> {
    if value.ticks() <= 0 {
        return Err(PmExecError::ZeroQuantity);
    }
    Ok(())
}

fn qty(ticks: i64) -> Result<Qty, PmExecError> {
    Qty::from_ticks(ticks).map_err(|_| PmExecError::Overflow)
}

fn add(a: Qty, b: Qty) -> Result<Qty, PmExecError> {
    qty(a
        .ticks()
        .checked_add(b.ticks())
        .ok_or(PmExecError::Overflow)?)
}

fn sub(a: Qty, b: Qty) -> Result<Qty, PmExecError> {
    qty(a
        .ticks()
        .checked_sub(b.ticks())
        .ok_or(PmExecError::Overflow)?)
}
