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

LatchHalt ==
  /\ riskMode' = "Halted"
  /\ haltEpoch' = IF riskMode = "Halted" THEN haltEpoch ELSE Bump(haltEpoch)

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

\* Partial or full fill, bounded by what is left of the maker order. A fill
\* while a hedge is pending adds to the same exposure and keeps its retry count.
PerpMakerFill ==
  /\ phase \in {"PerpMakerWorking", "AwaitingSpotHedge"}
  /\ openMakerExists
  /\ \E q \in 1..(MaxSliceQty - sliceFilled) :
       /\ unhedgedQty' = unhedgedQty + q
       /\ sliceFilled' = sliceFilled + q
       /\ openMakerExists' = (sliceFilled + q < MaxSliceQty)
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

SpotHedgeFailRetry ==
  /\ phase = "AwaitingSpotHedge"
  /\ retriesUsed < MaxRetries
  /\ retriesUsed' = retriesUsed + 1
  /\ UNCHANGED <<phase, riskMode, haltEpoch, approvedEpoch, unhedgedQty,
                 openMakerExists, sliceFilled, staleApprovalUsed>>

\* Fires when the last retry fails (retriesUsed = MaxRetries) or the 2-3 s
\* hedge deadline passes. The deadline can pass at any retry count, so the
\* action is enabled throughout AwaitingSpotHedge.
SpotHedgeExhaustedOrTimeout ==
  /\ phase = "AwaitingSpotHedge"
  /\ LatchHalt
  /\ openMakerExists' = FALSE
  /\ phase' = "AutoFlatteningPerp"
  /\ UNCHANGED <<approvedEpoch, unhedgedQty, retriesUsed, sliceFilled,
                 staleApprovalUsed>>

\* Reduce-only close of the unhedged perp lots. No risk-mode guard: a halt
\* must never block the flatten.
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

UniMmrDelever ==
  /\ riskMode = "Normal"
  /\ riskMode' = "DeleverOnly"
  /\ UNCHANGED <<phase, haltEpoch, approvedEpoch, unhedgedQty, retriesUsed,
                 openMakerExists, sliceFilled, staleApprovalUsed>>

\* Cancel all open orders and latch Halted. The epoch bump invalidates any
\* held approval without taking the token back.
HaltAll ==
  /\ riskMode # "Halted"
  /\ LatchHalt
  /\ CancelMaker
  /\ UNCHANGED <<approvedEpoch, unhedgedQty, retriesUsed, staleApprovalUsed>>

UniMmrOrDrawdownEmergency == HaltAll
WatchdogTimeout == HaltAll

\* Never rewinds haltEpoch, so a pre-halt approval stays invalid for good.
OperatorReset ==
  /\ riskMode # "Normal"
  /\ unhedgedQty = 0
  /\ ~openMakerExists
  /\ riskMode' = "Normal"
  /\ phase' = "Idle"
  /\ UNCHANGED <<haltEpoch, approvedEpoch, unhedgedQty, retriesUsed,
                 openMakerExists, sliceFilled, staleApprovalUsed>>

Next ==
  \/ ApproveOpen \/ DispatchPerpMaker \/ RejectApproval
  \/ PerpMakerCancel \/ PerpMakerFill
  \/ SpotHedgeSuccess \/ SpotHedgeFailRetry \/ SpotHedgeExhaustedOrTimeout
  \/ AutoFlattenComplete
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
