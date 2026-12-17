-------------------------- MODULE SignalAggregation --------------------------
\* Formal model of the 200-signal hierarchical aggregation and idempotent
\* decision-emission protocol for Binance TradFi perpetuals.
\*
\* Matches the pure fixed-point contract and 4-stage aggregation rules in:
\*   - crates/core/src/signal_contract.rs (SignalBundle, RuleAction, RegimeVerdict)
\*   - crates/strategies/src/aggregate.rs (4-stage i128 aggregate & Schmitt trigger)
\*   - crates/strategies/src/decision.rs  (StrategyDecision, DecisionFlatReason)
\*
\* Models:
\*   1. Monotonic per-symbol watermark/epoch progression (watermarkSeq, decisionTs).
\*   2. Strict causal admission (available_ts <= decision_ts); future inputs are
\*      rejected without mutating admitted state.
\*   3. Partial generator faults and stalls: families may vote, abstain, or fault,
\*      and the epoch barrier closes even under partial or total generator stalls
\*      (no deadlock under partial fault), enforcing MinActiveFamilies quorum.
\*   4. RuleFilter hard vetoes (Family 7) and RegimePermission::StandDown
\*      (including MarketRegime::SessionClosed) dominating all alpha votes.
\*   5. Conflict damping: agreement_bps = |N| * 10000 / G < ConflictFloorBps
\*      resolves strictly to Flat.
\*   6. Idempotent at-most-once decision emission: committed[sym, seq] is written
\*      at most once and remains immutable across crashes, restarts, and duplicate
\*      ingress replays.

EXTENDS Integers, FiniteSets

CONSTANTS
  Symbols,            \* Set of instrument symbols, e.g. {"XAUUSDT"}
  NumFamilies,        \* Number of modeled alpha families (e.g. 3 in model, 7 in code)
  MinActiveFamilies,  \* Minimum active voting families required (code: 2)
  ConflictFloorBps,   \* Minimum agreement_bps to allow non-flat target (code: 3000)
  MaxSeq,             \* Bound on watermark epochs per symbol
  MaxCrashes          \* Bound on crash/restart faults for liveness checking

ASSUME
  /\ Symbols # {}
  /\ NumFamilies \in Nat \ {0}
  /\ MinActiveFamilies \in 1..NumFamilies
  /\ ConflictFloorBps \in 0..10000
  /\ MaxSeq \in Nat \ {0}
  /\ MaxCrashes \in Nat

Families == 1..NumFamilies
Seqs == 1..MaxSeq
Phases == {"Idle", "Collecting", "Evaluated", "Committed"}
FamStates == {"Pending", "Long", "Short", "Abstain", "Faulted"}
Permissions == {"Allow", "ReduceOnly", "StandDown"}
Targets == {"None", "Flat", "Long", "Short"}
CommittedVals == {"Uncommitted", "Flat", "Long", "Short"}
FlatReasons == {
  "None",
  "RuleVeto",
  "StandDown",
  "QuorumLoss",
  "SignalConflict",
  "DeadbandOrZero"
}
Uncommitted == "Uncommitted"

Abs(x) == IF x < 0 THEN -x ELSE x
Max2(a, b) == IF a >= b THEN a ELSE b

\* Regime family weights matching MarketRegime::TrendingLowVol scaled by 1/1000
\* (F0=10_000, F1=8_000, F4=7_000 -> 10, 8, 7) so asymmetric non-zero-net
\* conflict (e.g. +10 vs -8 => agreement_bps = 1111 < 3000) is reachable.
FamilyWeight(f) == IF f = 1 THEN 10 ELSE IF f = 2 THEN 8 ELSE 7

RECURSIVE WeightedSum(_, _)
WeightedSum(S, signMap) ==
  IF S = {} THEN 0
  ELSE LET f == CHOOSE x \in S : TRUE
       IN signMap[f] * FamilyWeight(f) + WeightedSum(S \ {f}, signMap)

\* Derive integer agreement_bps = |N| * 10000 / G from weighted directional votes.
AgreementBps(netVal, grossVal) ==
  IF grossVal = 0
  THEN 0
  ELSE (Abs(netVal) * 10000) \div grossVal

AgreementClass(active, agBps) ==
  IF active = 0 THEN "None"
  ELSE IF agBps < ConflictFloorBps THEN "Conflict"
  ELSE "Aligned"

VARIABLES
  phase,            \* [Symbols -> Phases]
  watermarkSeq,     \* [Symbols -> 0..MaxSeq] current epoch sequence number
  decisionTs,       \* [Symbols -> 0..MaxSeq] monotonic logical decision timestamp
  admittedMaxTs,    \* [Symbols -> 0..(MaxSeq + 1)] max available_ts admitted in current epoch
  famStatus,        \* [Symbols -> [Families -> FamStates]]
  ruleVeto,         \* [Symbols -> BOOLEAN] any Family 7 RuleFilter vetoed
  regimePerm,       \* [Symbols -> Permissions] RegimePermission for current epoch
  evalActive,       \* [Symbols -> 0..NumFamilies] snapshot at barrier close
  evalAgreement,    \* [Symbols -> 0..10000] snapshot at barrier close
  evalVeto,         \* [Symbols -> BOOLEAN] snapshot at barrier close
  evalPerm,         \* [Symbols -> Permissions] snapshot at barrier close
  pendingTarget,    \* [Symbols -> Targets] decision computed at barrier close
  pendingReason,    \* [Symbols -> FlatReasons] flat reason computed at barrier close
  committed,        \* [Symbols -> [Seqs -> CommittedVals]] durable at-most-once decision
  emitCount,        \* [Symbols -> [Seqs -> 0..2]] durable emission count per (sym, seq)
  crashes           \* 0..MaxCrashes total crash-restarts observed

vars == <<
  phase, watermarkSeq, decisionTs, admittedMaxTs, famStatus,
  ruleVeto, regimePerm, evalActive, evalAgreement, evalVeto, evalPerm,
  pendingTarget, pendingReason, committed, emitCount, crashes
>>

TypeOK ==
  /\ phase \in [Symbols -> Phases]
  /\ watermarkSeq \in [Symbols -> 0..MaxSeq]
  /\ decisionTs \in [Symbols -> 0..MaxSeq]
  /\ admittedMaxTs \in [Symbols -> 0..(MaxSeq + 1)]
  /\ famStatus \in [Symbols -> [Families -> FamStates]]
  /\ ruleVeto \in [Symbols -> BOOLEAN]
  /\ regimePerm \in [Symbols -> Permissions]
  /\ evalActive \in [Symbols -> 0..NumFamilies]
  /\ evalAgreement \in [Symbols -> 0..10000]
  /\ evalVeto \in [Symbols -> BOOLEAN]
  /\ evalPerm \in [Symbols -> Permissions]
  /\ pendingTarget \in [Symbols -> Targets]
  /\ pendingReason \in [Symbols -> FlatReasons]
  /\ committed \in [Symbols -> [Seqs -> CommittedVals]]
  /\ emitCount \in [Symbols -> [Seqs -> 0..2]]
  /\ crashes \in 0..MaxCrashes

Init ==
  /\ phase = [s \in Symbols |-> "Idle"]
  /\ watermarkSeq = [s \in Symbols |-> 0]
  /\ decisionTs = [s \in Symbols |-> 0]
  /\ admittedMaxTs = [s \in Symbols |-> 0]
  /\ famStatus = [s \in Symbols |-> [f \in Families |-> "Pending"]]
  /\ ruleVeto = [s \in Symbols |-> FALSE]
  /\ regimePerm = [s \in Symbols |-> "Allow"]
  /\ evalActive = [s \in Symbols |-> 0]
  /\ evalAgreement = [s \in Symbols |-> 0]
  /\ evalVeto = [s \in Symbols |-> FALSE]
  /\ evalPerm = [s \in Symbols |-> "Allow"]
  /\ pendingTarget = [s \in Symbols |-> "None"]
  /\ pendingReason = [s \in Symbols |-> "None"]
  /\ committed = [s \in Symbols |-> [q \in Seqs |-> Uncommitted]]
  /\ emitCount = [s \in Symbols |-> [q \in Seqs |-> 0]]
  /\ crashes = 0

ResetVolatile(s) ==
  /\ admittedMaxTs' = [admittedMaxTs EXCEPT ![s] = 0]
  /\ famStatus' = [famStatus EXCEPT ![s] = [f \in Families |-> "Pending"]]
  /\ ruleVeto' = [ruleVeto EXCEPT ![s] = FALSE]
  /\ regimePerm' = [regimePerm EXCEPT ![s] = "Allow"]
  /\ evalActive' = [evalActive EXCEPT ![s] = 0]
  /\ evalAgreement' = [evalAgreement EXCEPT ![s] = 0]
  /\ evalVeto' = [evalVeto EXCEPT ![s] = FALSE]
  /\ evalPerm' = [evalPerm EXCEPT ![s] = "Allow"]
  /\ pendingTarget' = [pendingTarget EXCEPT ![s] = "None"]
  /\ pendingReason' = [pendingReason EXCEPT ![s] = "None"]

-----------------------------------------------------------------------------
\* Epoch start and causal input collection.

StartEpoch(s) ==
  /\ phase[s] = "Idle"
  /\ watermarkSeq[s] < MaxSeq
  /\ LET nextSeq == watermarkSeq[s] + 1 IN
     /\ phase' = [phase EXCEPT ![s] = "Collecting"]
     /\ watermarkSeq' = [watermarkSeq EXCEPT ![s] = nextSeq]
     /\ decisionTs' = [decisionTs EXCEPT ![s] = nextSeq]
     /\ ResetVolatile(s)
  /\ UNCHANGED <<committed, emitCount, crashes>>

\* Admit a causal family vote or explicit abstention (`available_ts <= decision_ts`).
AdmitCausalVote(s, f) ==
  /\ phase[s] = "Collecting"
  /\ famStatus[s][f] = "Pending"
  /\ \E vote \in {"Long", "Short", "Abstain"} :
       \E availTs \in {0, decisionTs[s]} :
         /\ availTs <= decisionTs[s]
         /\ famStatus' = [famStatus EXCEPT ![s][f] = vote]
         /\ admittedMaxTs' = [admittedMaxTs EXCEPT ![s] = Max2(@, availTs)]
  /\ UNCHANGED <<phase, watermarkSeq, decisionTs, ruleVeto, regimePerm,
                 evalActive, evalAgreement, evalVeto, evalPerm,
                 pendingTarget, pendingReason, committed, emitCount, crashes>>

\* Future observation (`available_ts > decision_ts`) is rejected at the boundary
\* (matching SignalBundle::new BarAfterDecision) without mutating admitted state.
RejectFutureObservation(s) ==
  /\ phase[s] = "Collecting"
  /\ \E availTs \in (decisionTs[s] + 1)..(MaxSeq + 1) :
       /\ availTs > decisionTs[s]
       /\ UNCHANGED vars

\* A signal family generator or upstream feed stalls or faults in this epoch.
GeneratorFaultOrStall(s, f) ==
  /\ phase[s] = "Collecting"
  /\ famStatus[s][f] = "Pending"
  /\ famStatus' = [famStatus EXCEPT ![s][f] = "Faulted"]
  /\ UNCHANGED <<phase, watermarkSeq, decisionTs, admittedMaxTs,
                 ruleVeto, regimePerm, evalActive, evalAgreement, evalVeto,
                 evalPerm, pendingTarget, pendingReason, committed, emitCount,
                 crashes>>

\* Family 7 RuleFilter emits RuleAction::Veto(_).
ApplyRuleVeto(s) ==
  /\ phase[s] = "Collecting"
  /\ ~ruleVeto[s]
  /\ ruleVeto' = [ruleVeto EXCEPT ![s] = TRUE]
  /\ UNCHANGED <<phase, watermarkSeq, decisionTs, admittedMaxTs, famStatus,
                 regimePerm, evalActive, evalAgreement, evalVeto, evalPerm,
                 pendingTarget, pendingReason, committed, emitCount, crashes>>

\* Regime classifier restricts permission (ReduceOnly or StandDown / SessionClosed).
SetRegimePermission(s) ==
  /\ phase[s] = "Collecting"
  /\ \E perm \in {"ReduceOnly", "StandDown"} :
       /\ perm # regimePerm[s]
       /\ regimePerm' = [regimePerm EXCEPT ![s] = perm]
  /\ UNCHANGED <<phase, watermarkSeq, decisionTs, admittedMaxTs, famStatus,
                 ruleVeto, evalActive, evalAgreement, evalVeto, evalPerm,
                 pendingTarget, pendingReason, committed, emitCount, crashes>>

-----------------------------------------------------------------------------
\* Watermark barrier close and 4-stage aggregation.
\* Enabled even if some or all families are Pending or Faulted so stalls never
\* trap the epoch barrier (unresolved Pending families are marked Faulted).

CloseBarrierAndAggregate(s) ==
  /\ phase[s] = "Collecting"
  /\ LET
       resolved == [f \in Families |->
                      IF famStatus[s][f] = "Pending" THEN "Faulted" ELSE famStatus[s][f]]
       activeSet == {f \in Families : resolved[f] \in {"Long", "Short"}}
       active == Cardinality(activeSet)
       signMap == [f \in Families |->
                     IF resolved[f] = "Long" THEN 1
                     ELSE IF resolved[f] = "Short" THEN -1
                     ELSE 0]
       absMap == [f \in Families |->
                    IF resolved[f] \in {"Long", "Short"} THEN 1 ELSE 0]
       netVal == WeightedSum(activeSet, signMap)
       grossVal == WeightedSum(activeSet, absMap)
       agBps == AgreementBps(netVal, grossVal)
       rawDir == IF netVal > 0 THEN "Long"
                 ELSE IF netVal < 0 THEN "Short"
                 ELSE "Flat"
       vetoed == ruleVeto[s]
       standDown == regimePerm[s] = "StandDown"
       quorumLost == active < MinActiveFamilies
       conflicted == agBps < ConflictFloorBps
     IN
       /\ famStatus' = [famStatus EXCEPT ![s] = resolved]
       /\ evalActive' = [evalActive EXCEPT ![s] = active]
       /\ evalAgreement' = [evalAgreement EXCEPT ![s] = agBps]
       /\ evalVeto' = [evalVeto EXCEPT ![s] = vetoed]
       /\ evalPerm' = [evalPerm EXCEPT ![s] = regimePerm[s]]
       /\ IF vetoed THEN
            /\ pendingTarget' = [pendingTarget EXCEPT ![s] = "Flat"]
            /\ pendingReason' = [pendingReason EXCEPT ![s] = "RuleVeto"]
          ELSE IF standDown THEN
            /\ pendingTarget' = [pendingTarget EXCEPT ![s] = "Flat"]
            /\ pendingReason' = [pendingReason EXCEPT ![s] = "StandDown"]
          ELSE IF quorumLost THEN
            /\ pendingTarget' = [pendingTarget EXCEPT ![s] = "Flat"]
            /\ pendingReason' = [pendingReason EXCEPT ![s] = "QuorumLoss"]
          ELSE IF conflicted THEN
            /\ pendingTarget' = [pendingTarget EXCEPT ![s] = "Flat"]
            /\ pendingReason' = [pendingReason EXCEPT ![s] = "SignalConflict"]
          ELSE
            \* Stage 4 Schmitt deadband / dampen-to-zero may still hold Flat,
            \* otherwise emit the consensus direction rawDir.
            \E out \in {rawDir, "Flat"} :
              /\ pendingTarget' = [pendingTarget EXCEPT ![s] = out]
              /\ pendingReason' = [pendingReason EXCEPT ![s] =
                                     IF out = "Flat" THEN "DeadbandOrZero" ELSE "None"]
       /\ phase' = [phase EXCEPT ![s] = "Evaluated"]
  /\ UNCHANGED <<watermarkSeq, decisionTs, admittedMaxTs, ruleVeto, regimePerm,
                 committed, emitCount, crashes>>

-----------------------------------------------------------------------------
\* Idempotent durable decision emission, acknowledgement, crash-restart, replay.

EmitDecision(s) ==
  /\ phase[s] = "Evaluated"
  /\ LET seq == watermarkSeq[s] IN
       IF committed[s][seq] = Uncommitted THEN
         /\ committed' = [committed EXCEPT ![s][seq] = pendingTarget[s]]
         /\ emitCount' = [emitCount EXCEPT ![s][seq] = @ + 1]
       ELSE
         \* Idempotent guard: already committed before a crash/restart; do not
         \* overwrite or emit a second decision for (s, seq).
         /\ UNCHANGED <<committed, emitCount>>
  /\ phase' = [phase EXCEPT ![s] = "Committed"]
  /\ UNCHANGED <<watermarkSeq, decisionTs, admittedMaxTs, famStatus,
                 ruleVeto, regimePerm, evalActive, evalAgreement, evalVeto,
                 evalPerm, pendingTarget, pendingReason, crashes>>

AckAndFinishEpoch(s) ==
  /\ phase[s] = "Committed"
  /\ phase' = [phase EXCEPT ![s] = "Idle"]
  /\ ResetVolatile(s)
  /\ UNCHANGED <<watermarkSeq, decisionTs, committed, emitCount, crashes>>

\* Crash and restart during any active epoch (including after durable commit but
\* before upstream acknowledgement). Volatile state resets to Collecting for the
\* same watermarkSeq while durable committed[s][seq] and emitCount[s][seq] persist.
CrashAndRestart(s) ==
  /\ crashes < MaxCrashes
  /\ phase[s] \in {"Collecting", "Evaluated", "Committed"}
  /\ crashes' = crashes + 1
  /\ phase' = [phase EXCEPT ![s] = "Collecting"]
  /\ ResetVolatile(s)
  /\ UNCHANGED <<watermarkSeq, decisionTs, committed, emitCount>>

\* Duplicate ingress replay for an already-committed (s, seq) while Idle.
\* Idempotently drops the duplicate without changing committed or emitCount.
DuplicateIngressReplay(s) ==
  /\ phase[s] = "Idle"
  /\ \E seq \in Seqs :
       /\ seq <= watermarkSeq[s]
       /\ committed[s][seq] # Uncommitted
       /\ UNCHANGED vars

Next ==
  \E s \in Symbols :
    \/ StartEpoch(s)
    \/ \E f \in Families : AdmitCausalVote(s, f)
    \/ RejectFutureObservation(s)
    \/ \E f \in Families : GeneratorFaultOrStall(s, f)
    \/ ApplyRuleVeto(s)
    \/ SetRegimePermission(s)
    \/ CloseBarrierAndAggregate(s)
    \/ EmitDecision(s)
    \/ AckAndFinishEpoch(s)
    \/ CrashAndRestart(s)
    \/ DuplicateIngressReplay(s)

\* Weak fairness on the watermark barrier, commit, and ack ensures that partial
\* or total generator stalls never trap an epoch in Collecting/Evaluated/Committed.
Fairness ==
  \A s \in Symbols :
    /\ WF_vars(CloseBarrierAndAggregate(s))
    /\ WF_vars(EmitDecision(s))
    /\ WF_vars(AckAndFinishEpoch(s))

Spec == Init /\ [][Next]_vars /\ Fairness

-----------------------------------------------------------------------------
\* Safety Invariants.

\* 1. Only causal observations (available_ts <= decision_ts) are ever admitted.
CausalAdmissionOnly ==
  \A s \in Symbols : admittedMaxTs[s] <= decisionTs[s]

\* 2. Any RuleFilter veto or RegimePermission::StandDown forces Flat.
VetoAndStandDownDominate ==
  \A s \in Symbols :
    (phase[s] \in {"Evaluated", "Committed"}
     /\ (evalVeto[s] \/ evalPerm[s] = "StandDown"))
    => pendingTarget[s] = "Flat"

\* 3. Low agreement (agreement_bps < ConflictFloorBps) forces Flat.
ConflictResolvesToFlat ==
  \A s \in Symbols :
    (phase[s] \in {"Evaluated", "Committed"}
     /\ evalActive[s] >= MinActiveFamilies
     /\ evalAgreement[s] < ConflictFloorBps)
    => pendingTarget[s] = "Flat"

\* 4. Loss of family quorum (active < MinActiveFamilies) forces Flat.
NoTradeOnQuorumLoss ==
  \A s \in Symbols :
    (phase[s] \in {"Evaluated", "Committed"}
     /\ evalActive[s] < MinActiveFamilies)
    => pendingTarget[s] = "Flat"

\* 5. At-most-once idempotent commit per (symbol, watermark_seq).
IdempotentDecisionEmission ==
  \A s \in Symbols, q \in Seqs :
    /\ emitCount[s][q] <= 1
    /\ (emitCount[s][q] = 1) <=> (committed[s][q] # Uncommitted)

\* Temporal action safety: once committed, committed[s][q] is immutable and
\* watermarkSeq never rewinds.
CommittedDecisionImmutable ==
  [][\A s \in Symbols, q \in Seqs :
       committed[s][q] # Uncommitted => committed'[s][q] = committed[s][q]]_vars

WatermarkMonotonic ==
  [][\A s \in Symbols : watermarkSeq'[s] >= watermarkSeq[s]]_vars

\* 6. Liveness / deadlock freedom under partial or total generator faults:
\*    every epoch that begins Collecting eventually closes its barrier,
\*    durably commits a decision, and returns to Idle.
NoDeadlockUnderPartialFault ==
  \A s \in Symbols :
    (phase[s] = "Collecting") ~>
      (phase[s] = "Idle"
       /\ watermarkSeq[s] \in Seqs
       /\ committed[s][watermarkSeq[s]] # Uncommitted)

=============================================================================
