----------------------------- MODULE PmCarrySlice -----------------------------
\* One 2-leg PM carry slice: USD-M Post-Only perp maker first, then a Cross
\* Margin spot IOC hedge with bounded retries, auto-flatten on exhaustion, and
\* a HaltEpoch latch that only an operator reset clears.
\* Source: docs/blueprint-pm-carry.md (Milestone 2) and crates/risk/src/pm_gate.rs.
\* Quantities are abstract lots, 0..MaxSliceQty per slice.

EXTENDS Integers

CONSTANTS MaxEpoch,     \* bound on halts; at MaxEpoch the gate refuses new approvals
          MaxSliceQty,  \* perp maker order size of one slice, in lots
          MaxRetries    \* spot hedge retries after the first attempt (blueprint: 3)

ASSUME MaxEpoch \in Nat /\ MaxSliceQty \in Nat \ {0} /\ MaxRetries \in Nat

Phases == {"Idle", "PerpMakerWorking", "AwaitingSpotHedge",
           "AutoFlatteningPerp", "FlattenedAndHalted"}
Modes  == {"Normal", "DeleverOnly", "Halted"}
NoApproval == -1

VARIABLES
  phase,             \* slice executor phase
  riskMode,          \* PmRiskMode; only OperatorReset de-escalates
  haltEpoch,         \* HaltEpoch; bumps on entry to Halted, never rewinds
  approvedEpoch,     \* epoch of the held opening approval, or NoApproval
  unhedgedQty,       \* perp lots filled and not yet hedged or flattened
  retriesUsed,       \* failed spot hedge attempts retried for the current exposure
  openMakerExists,   \* the slice's perp maker order rests on the venue
  sliceFilled,       \* perp lots filled from the current maker order
  staleApprovalUsed  \* ghost: an approval from an older epoch was dispatched

vars == <<phase, riskMode, haltEpoch, approvedEpoch, unhedgedQty, retriesUsed,
          openMakerExists, sliceFilled, staleApprovalUsed>>

TypeOK ==
  /\ phase \in Phases
  /\ riskMode \in Modes
  /\ haltEpoch \in 0..MaxEpoch
  /\ approvedEpoch \in {NoApproval} \cup (0..MaxEpoch)
  /\ unhedgedQty \in 0..MaxSliceQty
  /\ retriesUsed \in 0..MaxRetries
  /\ openMakerExists \in BOOLEAN
  /\ sliceFilled \in 0..MaxSliceQty
  /\ staleApprovalUsed \in BOOLEAN

Init ==
  /\ phase = "Idle"
  /\ riskMode = "Normal"
  /\ haltEpoch = 0
  /\ approvedEpoch = NoApproval
  /\ unhedgedQty = 0
  /\ retriesUsed = 0
  /\ openMakerExists = FALSE
  /\ sliceFilled = 0
  /\ staleApprovalUsed = FALSE

\* Saturates instead of wrapping. ApproveOpen refuses at MaxEpoch, so a
\* saturated halt cannot revalidate an approval (the Rust gate poisons itself).
Bump(e) == IF e < MaxEpoch THEN e + 1 ELSE e

\* Always bumps on halt (saturating at MaxEpoch), even if already Halted,
\* matching PmRiskGate::latch_halt.
LatchHalt ==
  /\ riskMode' = "Halted"
  /\ haltEpoch' = Bump(haltEpoch)

\* Cancel the resting maker. A slice with no fill left to hedge goes back to Idle.
CancelMaker ==
  /\ openMakerExists' = FALSE
  /\ phase' = IF phase = "PerpMakerWorking" THEN "Idle" ELSE phase
  /\ sliceFilled' = IF phase = "PerpMakerWorking" THEN 0 ELSE sliceFilled

-----------------------------------------------------------------------------
\* Opening authority (affine ApprovedOrder stamped with the current epoch).

ApproveOpen ==
  /\ phase = "Idle"
  /\ riskMode = "Normal"
  /\ approvedEpoch = NoApproval
  /\ haltEpoch < MaxEpoch
  /\ approvedEpoch' = haltEpoch
  /\ UNCHANGED <<phase, riskMode, haltEpoch, unhedgedQty, retriesUsed,
                 openMakerExists, sliceFilled, staleApprovalUsed>>

\* Consumes the approval. The epoch guard is what keeps the ghost FALSE.
DispatchPerpMaker ==
  /\ phase = "Idle"
  /\ riskMode = "Normal"
  /\ approvedEpoch = haltEpoch
  /\ staleApprovalUsed' = (approvedEpoch # haltEpoch)
  /\ approvedEpoch' = NoApproval
  /\ openMakerExists' = TRUE
  /\ phase' = "PerpMakerWorking"
  /\ UNCHANGED <<riskMode, haltEpoch, unhedgedQty, retriesUsed, sliceFilled>>

\* Risk-reducing maker slice allowed while in DeleverOnly (never in Halted,
\* preserving NoOpenMakerWhileHalted). Leaves opening approvedEpoch untouched.
DispatchReduceInDelever ==
  /\ phase = "Idle"
  /\ riskMode = "DeleverOnly"
  /\ openMakerExists' = TRUE
  /\ phase' = "PerpMakerWorking"
  /\ UNCHANGED <<riskMode, haltEpoch, approvedEpoch, unhedgedQty, retriesUsed,
                 sliceFilled, staleApprovalUsed>>

\* The gate refuses a stale or out-of-mode approval; consuming it spends it.
RejectApproval ==
  /\ approvedEpoch # NoApproval
  /\ ~(approvedEpoch = haltEpoch /\ riskMode = "Normal")
  /\ approvedEpoch' = NoApproval
  /\ UNCHANGED <<phase, riskMode, haltEpoch, unhedgedQty, retriesUsed,
                 openMakerExists, sliceFilled, staleApprovalUsed>>

-----------------------------------------------------------------------------
\* Perp maker leg.

\* Cancels the resting maker. In AwaitingSpotHedge this cancels the remainder.
PerpMakerCancel ==
  /\ openMakerExists
  /\ CancelMaker
  /\ UNCHANGED <<riskMode, haltEpoch, approvedEpoch, unhedgedQty, retriesUsed,
                 staleApprovalUsed>>

\* Partial or full fill, bounded by what is left of the maker order. A slice
\* may have target_qty < MaxSliceQty, so a fill below MaxSliceQty can also
\* complete the resting maker order. A fill while a hedge is pending adds to
\* the same exposure and keeps its retry count.
PerpMakerFill ==
  /\ phase \in {"PerpMakerWorking", "AwaitingSpotHedge"}
  /\ openMakerExists
  /\ \E q \in 1..(MaxSliceQty - sliceFilled) :
       /\ unhedgedQty' = unhedgedQty + q
       /\ sliceFilled' = sliceFilled + q
       /\ openMakerExists' \in (IF sliceFilled + q < MaxSliceQty
                                THEN {TRUE, FALSE}
                                ELSE {FALSE})
  /\ phase' = "AwaitingSpotHedge"
  /\ retriesUsed' = IF phase = "PerpMakerWorking" THEN 0 ELSE retriesUsed
  /\ UNCHANGED <<riskMode, haltEpoch, approvedEpoch, staleApprovalUsed>>

-----------------------------------------------------------------------------
\* Spot hedge leg. Allowed in every risk mode: hedging reduces exposure.

SpotHedgeSuccess ==
  /\ phase = "AwaitingSpotHedge"
  /\ unhedgedQty' = 0
  /\ retriesUsed' = 0
  /\ phase' = IF openMakerExists THEN "PerpMakerWorking" ELSE "Idle"
  /\ sliceFilled' = IF openMakerExists THEN sliceFilled ELSE 0
  /\ UNCHANGED <<riskMode, haltEpoch, approvedEpoch, openMakerExists,
                 staleApprovalUsed>>

\* Missed or partially filled spot IOC: spends one retry and may reduce
\* unhedgedQty if the IOC partially filled.
SpotHedgeFailRetry ==
  /\ phase = "AwaitingSpotHedge"
  /\ retriesUsed < MaxRetries
  /\ \E u \in 1..unhedgedQty : unhedgedQty' = u
  /\ retriesUsed' = retriesUsed + 1
  /\ UNCHANGED <<phase, riskMode, haltEpoch, approvedEpoch,
                 openMakerExists, sliceFilled, staleApprovalUsed>>

\* In-flight spot IOC filled its full request while a later perp fill queued
\* behind it: strictly reduces unhedgedQty and opens a fresh retry budget.
SpotHedgePartialQueued ==
  /\ phase = "AwaitingSpotHedge"
  /\ unhedgedQty > 1
  /\ \E u \in 1..(unhedgedQty - 1) : unhedgedQty' = u
  /\ retriesUsed' = 0
  /\ UNCHANGED <<phase, riskMode, haltEpoch, approvedEpoch,
                 openMakerExists, sliceFilled, staleApprovalUsed>>

\* Fires when the last retry fails (retriesUsed = MaxRetries) or the 2-3 s
\* hedge deadline passes. A final partial IOC fill may reduce unhedgedQty
\* before auto-flatten starts; retriesUsed resets to 0 outside a hedge.
SpotHedgeExhaustedOrTimeout ==
  /\ phase = "AwaitingSpotHedge"
  /\ LatchHalt
  /\ openMakerExists' = FALSE
  /\ phase' = "AutoFlatteningPerp"
  /\ retriesUsed' = 0
  /\ \E u \in 1..unhedgedQty : unhedgedQty' = u
  /\ UNCHANGED <<approvedEpoch, sliceFilled, staleApprovalUsed>>

\* Partial fill of the auto-flatten market order: strictly reduces unhedgedQty.
AutoFlattenPartial ==
  /\ phase = "AutoFlatteningPerp"
  /\ unhedgedQty > 1
  /\ \E q \in 1..(unhedgedQty - 1) : unhedgedQty' = unhedgedQty - q
  /\ UNCHANGED <<phase, riskMode, haltEpoch, approvedEpoch, retriesUsed,
                 openMakerExists, sliceFilled, staleApprovalUsed>>

\* Final reduce-only close of the unhedged perp lots. No risk-mode guard: a
\* halt must never block the flatten.
AutoFlattenComplete ==
  /\ phase = "AutoFlatteningPerp"
  /\ unhedgedQty' = 0
  /\ retriesUsed' = 0
  /\ sliceFilled' = 0
  /\ phase' = "FlattenedAndHalted"
  /\ UNCHANGED <<riskMode, haltEpoch, approvedEpoch, openMakerExists,
                 staleApprovalUsed>>

-----------------------------------------------------------------------------
\* Risk events.

\* Escalating from Normal to DeleverOnly cancels resting makers atomically.
UniMmrDelever ==
  /\ riskMode = "Normal"
  /\ riskMode' = "DeleverOnly"
  /\ CancelMaker
  /\ UNCHANGED <<haltEpoch, approvedEpoch, unhedgedQty, retriesUsed,
                 staleApprovalUsed>>

\* Cancel all open orders and latch Halted. Bumps haltEpoch even when already
\* Halted, invalidating any held approval without taking the token back.
HaltAll ==
  /\ LatchHalt
  /\ CancelMaker
  /\ UNCHANGED <<approvedEpoch, unhedgedQty, retriesUsed, staleApprovalUsed>>

UniMmrOrDrawdownEmergency == HaltAll
WatchdogTimeout == HaltAll

\* Never rewinds haltEpoch, so a pre-halt approval stays invalid for good.
\* From Halted, may de-escalate to Normal or DeleverOnly (if uniMMR is still
\* in the delever band); from DeleverOnly, de-escalates to Normal.
OperatorReset ==
  /\ riskMode # "Normal"
  /\ unhedgedQty = 0
  /\ ~openMakerExists
  /\ riskMode' \in IF riskMode = "Halted" THEN {"Normal", "DeleverOnly"} ELSE {"Normal"}
  /\ phase' = "Idle"
  /\ UNCHANGED <<haltEpoch, approvedEpoch, unhedgedQty, retriesUsed,
                 openMakerExists, sliceFilled, staleApprovalUsed>>

Next ==
  \/ ApproveOpen \/ DispatchPerpMaker \/ DispatchReduceInDelever \/ RejectApproval
  \/ PerpMakerCancel \/ PerpMakerFill
  \/ SpotHedgeSuccess \/ SpotHedgeFailRetry \/ SpotHedgePartialQueued
  \/ SpotHedgeExhaustedOrTimeout
  \/ AutoFlattenPartial \/ AutoFlattenComplete
  \/ UniMmrDelever \/ UniMmrOrDrawdownEmergency \/ WatchdogTimeout
  \/ OperatorReset

\* The hedge deadline eventually fires and the flatten eventually completes.
Spec == Init /\ [][Next]_vars
             /\ WF_vars(SpotHedgeExhaustedOrTimeout)
             /\ WF_vars(AutoFlattenComplete)

-----------------------------------------------------------------------------
\* Safety.

NoUnhedgedBeyondOneSlice == unhedgedQty <= MaxSliceQty
NoOpenMakerWhileHalted == riskMode = "Halted" => ~openMakerExists
ApprovalsNotUsedAcrossHalt == ~staleApprovalUsed
HedgeExhaustionTriggersFlattenAndHalt == phase = "AutoFlatteningPerp" => riskMode = "Halted"
IdleMeansZeroUnhedged == phase \in {"Idle", "FlattenedAndHalted"} => unhedgedQty = 0

EpochNeverRewinds == [][haltEpoch' >= haltEpoch]_vars

\* Liveness.

UnhedgedEventuallyResolved == (unhedgedQty > 0) ~> (unhedgedQty = 0)

=============================================================================
