-------------------------- MODULE PmCarrySliceTrace --------------------------
\* Trace validation for crates/execution/src/pm_carry. TLC accepts a JSONL
\* trace iff some behavior of PmCarrySlice!Spec produces it line by line.
\*
\* Trace contract (one JSON object per line, see README-pm-carry.md):
\*   line 1 is the state before the first transition; every later line is the
\*   state after exactly one transition. Fields:
\*     phase         one of PmCarrySlice!Phases
\*     risk_mode     "Normal" | "DeleverOnly" | "Halted" (cause dropped)
\*     halt_epoch    HaltEpoch as an integer
\*     unhedged_qty  unhedged perp quantity in lots of one slice, 0..MaxSliceQty
\*     retries_used  failed spot hedge attempts retried for the current exposure
\* approvedEpoch, openMakerExists and sliceFilled stay hidden: TLC searches
\* every value of them consistent with the observed lines.
\*
\* TLC has no JSON reader in the pinned tla2tools.jar, so a generated module
\* MCPmCarrySliceTrace (README-pm-carry.md, jq) EXTENDS this one and defines
\* TraceData; its cfg binds TraceLog <- TraceData.

EXTENDS PmCarrySlice, Naturals, Sequences

CONSTANT TraceLog   \* Seq of records with the five fields above

VARIABLE l          \* index of the trace line the current state matches

Observed(line) ==
  /\ phase = line.phase
  /\ riskMode = line.risk_mode
  /\ haltEpoch = line.halt_epoch
  /\ unhedgedQty = line.unhedged_qty
  /\ retriesUsed = line.retries_used

TraceInit ==
  /\ l = 1
  /\ Init
  /\ Observed(TraceLog[1])

\* A line that repeats the previous observation may also be a step that left
\* the model state unchanged.
TraceNext ==
  /\ l < Len(TraceLog)
  /\ l' = l + 1
  /\ Next \/ UNCHANGED vars
  /\ Observed(TraceLog[l])'   \* primes l too, so this reads line l + 1

TraceSpec == TraceInit /\ [][TraceNext]_<<vars, l>>

\* The pinned TLC has no POSTCONDITION, so acceptance is an inverted check:
\* TLC reports "Invariant TraceNotFullyConsumed is violated" (exit 12) iff some
\* behavior consumes every line, and prints that behavior with the hidden
\* variables filled in. A clean finish (exit 0) means the trace is rejected;
\* the reported search depth d says line d + 1 is the first unmatched line.
TraceNotFullyConsumed == l < Len(TraceLog)

=============================================================================
