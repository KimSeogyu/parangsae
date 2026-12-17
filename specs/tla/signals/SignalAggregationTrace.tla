------------------------ MODULE SignalAggregationTrace ------------------------
\* Trace validation for Rust 200-signal aggregation + idempotent emission traces.
\* TLC accepts a JSONL trace iff some behavior of SignalAggregation!Spec produces
\* every observed trace line in order.
\*
\* Trace contract (one JSON object per line after projection by signal-trace-check.sh):
\*   line 1 is the initial Idle state; each later line is an observed protocol state.
\*   Fields per projected line:
\*     phase             "Idle" | "Collecting" | "Evaluated" | "Committed"
\*     watermark_seq     integer 0..MaxSeq
\*     max_avail_ts      integer 0..(MaxSeq + 1) (<= watermark_seq when causal)
\*     eval_active       integer 0..NumFamilies
\*     agreement_class   "None" | "Conflict" | "Aligned"
\*     rule_veto         BOOLEAN
\*     regime_permission "Allow" | "ReduceOnly" | "StandDown"
\*     target            "None" | "Flat" | "Long" | "Short"
\*     flat_reason       "None" | "RuleVeto" | "StandDown" | "QuorumLoss"
\*                       | "SignalConflict" | "DeadbandOrZero"
\*     committed_target  "Uncommitted" | "Flat" | "Long" | "Short"
\*     emit_count        integer 0..2
\*
\* Hidden micro-steps inside Collecting (AdmitCausalVote, GeneratorFaultOrStall,
\* ApplyRuleVeto, SetRegimePermission) may execute while l stays on a Collecting
\* line so both fine-grained traces and bar-level Rust StrategyDecision traces
\* validate directly against SignalAggregation!Next without duplicating logic.

EXTENDS SignalAggregation, Naturals, Sequences

CONSTANTS
  TraceSym,   \* The single symbol selected from the trace (must be in Symbols)
  TraceLog    \* Seq of projected records matching the schema above

VARIABLE l    \* 1-based index of the trace line matched by the current state

CommittedTargetOf(val) == val

Observed(line) ==
  /\ phase[TraceSym] = line.phase
  /\ watermarkSeq[TraceSym] = line.watermark_seq
  /\ admittedMaxTs[TraceSym] = line.max_avail_ts
  /\ IF line.phase \in {"Evaluated", "Committed"} THEN
       /\ evalActive[TraceSym] = line.eval_active
       /\ AgreementClass(evalActive[TraceSym], evalAgreement[TraceSym]) = line.agreement_class
       /\ evalVeto[TraceSym] = line.rule_veto
       /\ evalPerm[TraceSym] = line.regime_permission
       /\ pendingTarget[TraceSym] = line.target
       /\ pendingReason[TraceSym] = line.flat_reason
     ELSE
       TRUE
  /\ IF line.watermark_seq > 0 THEN
       /\ CommittedTargetOf(committed[TraceSym][line.watermark_seq]) = line.committed_target
       /\ emitCount[TraceSym][line.watermark_seq] = line.emit_count
     ELSE
       /\ line.committed_target = "Uncommitted"
       /\ line.emit_count = 0

\* Internal collection steps that refine the hidden Collecting state before the
\* barrier closes on the next observed trace line.
CollectingSubStep ==
  /\ phase[TraceSym] = "Collecting"
  /\ \/ \E f \in Families : AdmitCausalVote(TraceSym, f)
     \/ \E f \in Families : GeneratorFaultOrStall(TraceSym, f)
     \/ ApplyRuleVeto(TraceSym)
     \/ SetRegimePermission(TraceSym)

TraceInit ==
  /\ l = 1
  /\ Init
  /\ Observed(TraceLog[1])

TraceNext ==
  /\ l < Len(TraceLog)
  /\ \/ /\ l' = l + 1
        /\ (Next \/ UNCHANGED vars)
        /\ Observed(TraceLog[l])'   \* primes state variables and l (reads line l + 1)
     \/ /\ TraceLog[l].phase = "Collecting"
        /\ l' = l
        /\ CollectingSubStep

TraceSpec == TraceInit /\ [][TraceNext]_<<vars, l>>

\* Inverted acceptance check (same convention as PmCarrySliceTrace.tla):
\* TLC exits 12 with "Invariant TraceNotFullyConsumed is violated" iff some valid
\* behavior of SignalAggregation!Spec consumes every line of TraceLog.
TraceNotFullyConsumed == l < Len(TraceLog)

=============================================================================
