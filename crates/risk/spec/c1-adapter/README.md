# C1 adapter obligations

This SGD v2 finite-owned model checks one supported closing episode at the C1 adapter boundary. The finite baseline completed under the native SGD model checker, and both deliberate regressions failed their named invariants. No generated Rust owner or runtime refinement proof was produced.

This model does not replace `CarryLedger`, `CarryEngine`, or `C1ControlMachine`. It introduces no new Rust consumer, arming state, monetary writer, dependency, or effect. The project files select SGD v2 only for a finite model-only witness. The Rust target and class name are schema configuration, not permission to build or integrate a second generated owner.

## Product and scheduled work

The model tracks ten scalar variables across independent lifetimes:

| Variable | Meaning |
| --- | --- |
| `position` | `Open`, `Closing`, or `Settled` physical position with authoritative cuts. |
| `capturedSettlement` | `Pending` when any captured boundary remains unpaid, or `Paid` when the unpaid projection of the whole map is empty. Paid history stays retained. |
| `turn` | Required risk timer, ready work, boundary drain, drained decision, or completed episode. |
| `observationCut` | Receipt knowledge before `E`, at `E`, or still unpublished at `E`. |
| `economicBeforeE` | Physical fill is strictly before exclusive `E`. |
| `sourceBeforeE` | Used source keys are strictly before exclusive `E`. |
| `closeRequested` | The required timer turn requested the supported native close. |
| `cutApplied`, `drained`, `outcome` | Episode observations, not application capabilities. |

`Init` starts with an open position and a captured unpaid boundary. The environment can pay the map independently, including after position settlement. A payment leaving another boundary unpaid is an explicit stuttering event. The model never treats a single payment as proof that the whole map is paid.

`ProcessRequiredRiskTick` must run before any boundary work can advance, and it must request close even while `capturedSettlement` is `Pending`. Each boundary case must then pass `DrainAlreadyAdmittedCut` before `DecideAtSemanticE`. This program counter expresses the scheduling obligation because an optional `BeginExit` transition would not catch the old wait.

This episode's precondition covers known exposure and a supported close request only. Missing indispensable inputs, an unresolved order, an unaffordable close, or another unsupported native case are not converted into a guaranteed dispatch. Those cases keep their native technical refusal obligations.

An admitted receipt with `R <= E` can settle a physical fill and source key strictly before `E`. The model decision occurs at semantic `E`. A cut still unpublished at `E` cannot be applied later to repair that decision. The `E + 1 ms` valuation flush sits outside the closing episode and does not extend it.

`Closed` requires both `position` equal to `Settled` and an empty unpaid settlement projection. `MayReportSettledIdle` describes eligibility for native `AllSettledIdle` feedback and is not a second arming owner. The generated opportunity owner still controls what that feedback permits.

## Checks and faults

The baseline model enforces six invariants:

| Invariant | Obligation |
| --- | --- |
| `RiskTickRequestsClose` | A processed required risk turn cannot leave the supported close unrequested. |
| `BoundaryDecisionFollowsDrain` | No boundary result precedes the required receipt and cut drain. |
| `ClosedRequiresSettledProduct` | Physical settlement alone cannot clear captured cash liability. |
| `LawfulEqualityCompletes` | A fully settled admitted equality case cannot be rejected by a strict observation cut. |
| `UnpublishedCannotRescue` | `R > E` never becomes an applied cut in this episode. |
| `PhysicalAndSourceCutExclusive` | Inclusive knowledge never authorizes physical or source keys at or after `E`. |

`C1AdapterObligationsBadWait.cfg` restores the former payment wait and must fail `RiskTickRequestsClose`. `C1AdapterObligationsBadStrict.cfg` keeps lawful cut drain, restores the former strict observation result, and must fail `LawfulEqualityCompletes`. Both keep every baseline invariant.

All model variables are finite scalars. The graph has one initial state, a deterministic successor per named action, and finite size. Payments, source classifications, and completion are abstract events. No amount, full map, receipt identity, unbounded clock, quantity, floating-point value, or account is encoded as an opaque equality token.

The model covers one final-close episode as a model bound, not a one-pair or two-pair runtime cap. It does not duplicate the repeated-cycle opportunity model in `crates/risk/spec/c1/`.

## Native correspondence

Read [`native-binding.json`](native-binding.json) before interpreting results. It maps the model to the actor fixture names and guards at the 31-case source checkpoint and distinguishes author-passed native results from final independent acceptance.

The model assumes truthful classification of required timer turns, source cuts, complete position settlement, and the entire unpaid map. It cannot force an arbitrary caller to emit those events truthfully. The mapping is a review and behavior-test obligation, not an AST binding or a refinement proof.

The raw-to-executed price owner, financial arithmetic, `qS` capture, asset fees, margin, reservations, liquidity, and fixed-point rounding remain in native Rust owners. [`C1OpportunityControl`](../c1/README.md) evidence remains separate and does not prove these adapter obligations.

This model makes no fairness or liveness claim. `Spec` permits stuttering. The scheduler contract forbids advancing work past an unprocessed required turn, but it does not prove that an external caller supplies every timer event. No storage, persistence, restart, multi-writer, exchange, or readiness claim follows.

## Model evidence

The native model-only run completed breadth-first exploration across all ten scalar variables with 34 nodes, 66 labeled edges, and no queued state. The old-wait control failed `RiskTickRequestsClose` immediately after the required timer ran. The strict-observation control failed `LawfulEqualityCompletes` after an admitted equality cut and paid captured settlements. Both are invariant counterexamples, not parser errors.

Readback of the exported graph confirmed that all four key states are reachable. Those states are settled positions with pending payment, lawful equality completion, unpublished technical refusal, and invalid physical or source-cut refusal. The launcher cap was 512 MiB with one worker, and the TLC header reported 455 MB heap and 64 MB offheap. No 256 MiB or hosted execution is claimed. Kani and new native application tests did not run in this model unit.

## Verification command

`npm --prefix spec/sgd run verify` executes [`verify.py`](verify.py) with a fresh output directory, running the baseline and both fault cases without modifying CI workflows or required checks.

To invoke the checker directly with a fresh output directory, run:

```bash
python3 crates/risk/spec/c1-adapter/verify.py \
	--jar specs/tla/tla2tools.jar \
	--out /path/to/new/c1-adapter-evidence
```

The runner checks the pinned JAR, enforces a 512 MiB Java heap, one worker, and a 120-second timeout per case. The three project files (`project.json`, `project-bad-wait.json`, and `project-bad-strict.json`) are for model-only `sgd_model` checks. Do not run `sgd_build` or generate a Rust consumer under this authorization. Preserve TLC and inspection receipts when running locally.
