--------------------------- MODULE ArchitecturePolicy ---------------------------
\* Architecture policy for this workspace. This file is the only normative copy.
\*
\* The finite model checks set well-formedness: every referenced module is in
\* Modules, no dependency is a self-edge, each Type.field has one writer, each
\* capability and effect is in its vocabulary, FloatAllowed is a subset of
\* Modules, and each path owner is in Owners. It does not prove that Rust
\* matches a behavioral spec. Generated transition guards are follow-up M1.
\* There is no liveness property. The clock toggles so TLC deadlock checking
\* stays enabled; the clock is not policy state.
\*
\* Encoded so the current tree passes, and recorded here because they are not
\* the intent:
\* parangsae-backtest is allowed process because tests/paper_input_admission.rs
\* and tests/pm_carry_tlc_trace.rs spawn commands. It does not submit an order.
\* parangsae-execution is not allowed net or process. It is allowed env because
\* tests read PROPTEST_CASES with std::env::var. That read is not an order path.
\* The scanner still sees it.
\* parangsae-core, parangsae-signals, and parangsae-backtest have zero net
\* effect. parangsae-backtest is outside FloatAllowed; floating-point research
\* evaluation lives in parangsae-eval.
\* Writers are the sim ledger money fields. network_order_submit has no Rust
\* definition yet; the paper lifecycle does not call it. holdout_read is a
\* window check in the backtest batch, not a tape-loader function.

EXTENDS FiniteSets

Modules == {
  "parangsae-backtest",
  "parangsae-backtestkit",
  "parangsae-collector",
  "parangsae-core",
  "parangsae-eval",
  "parangsae-execution",
  "parangsae-forward-ledger",
  "parangsae-paper-runners",
  "parangsae-pit",
  "parangsae-regime",
  "parangsae-risk",
  "parangsae-signals",
  "parangsae-sim",
  "parangsae-strategies",
  "sgd-symbolic-factwriteenvelope-281ebc3217c8",
  "xtask"
}

Owners == {
  "Backtest Builder",
  "Data Engineer",
  "Execution Builder",
  "Ops/Release",
  "Quant Researcher",
  "Risk/Portfolio",
  "Signal Builder"
}

Effects == {"env", "fs_write", "net", "process"}

Capabilities == {"holdout_read", "network_order_submit"}

FloatAllowed == {"parangsae-eval", "parangsae-signals"}

AllowedDependencies == {
  <<"parangsae-backtest", "parangsae-core">>,
  <<"parangsae-backtest", "parangsae-execution">>,
  <<"parangsae-backtest", "parangsae-regime">>,
  <<"parangsae-backtest", "parangsae-risk">>,
  <<"parangsae-backtest", "parangsae-signals">>,
  <<"parangsae-backtest", "parangsae-sim">>,
  <<"parangsae-backtest", "parangsae-strategies">>,
  <<"parangsae-backtestkit", "parangsae-core">>,
  <<"parangsae-backtestkit", "parangsae-pit">>,
  <<"parangsae-backtestkit", "parangsae-sim">>,
  <<"parangsae-collector", "parangsae-core">>,
  <<"parangsae-collector", "sgd-symbolic-factwriteenvelope-281ebc3217c8">>,
  <<"parangsae-eval", "parangsae-backtest">>,
  <<"parangsae-eval", "parangsae-backtestkit">>,
  <<"parangsae-eval", "parangsae-core">>,
  <<"parangsae-eval", "parangsae-execution">>,
  <<"parangsae-eval", "parangsae-forward-ledger">>,
  <<"parangsae-eval", "parangsae-pit">>,
  <<"parangsae-eval", "parangsae-regime">>,
  <<"parangsae-eval", "parangsae-risk">>,
  <<"parangsae-eval", "parangsae-signals">>,
  <<"parangsae-eval", "parangsae-sim">>,
  <<"parangsae-eval", "parangsae-strategies">>,
  <<"parangsae-execution", "parangsae-core">>,
  <<"parangsae-execution", "parangsae-risk">>,
  <<"parangsae-execution", "parangsae-sim">>,
  <<"parangsae-forward-ledger", "parangsae-core">>,
  <<"parangsae-paper-runners", "parangsae-backtest">>,
  <<"parangsae-paper-runners", "parangsae-core">>,
  <<"parangsae-paper-runners", "parangsae-execution">>,
  <<"parangsae-paper-runners", "parangsae-regime">>,
  <<"parangsae-paper-runners", "parangsae-risk">>,
  <<"parangsae-paper-runners", "parangsae-signals">>,
  <<"parangsae-paper-runners", "parangsae-sim">>,
  <<"parangsae-paper-runners", "parangsae-strategies">>,
  <<"parangsae-pit", "parangsae-core">>,
  <<"parangsae-regime", "parangsae-core">>,
  <<"parangsae-risk", "parangsae-core">>,
  <<"parangsae-signals", "parangsae-core">>,
  <<"parangsae-sim", "parangsae-core">>,
  <<"parangsae-strategies", "parangsae-core">>,
  <<"parangsae-strategies", "parangsae-regime">>,
  <<"parangsae-strategies", "parangsae-signals">>
}

AllowedStateWriters == {
  <<"parangsae-risk", "RiskGate.portfolio">>,
  <<"parangsae-sim", "Ledger.cash">>,
  <<"parangsae-sim", "Ledger.fees_paid">>,
  <<"parangsae-sim", "Ledger.funding_net">>,
  <<"parangsae-sim", "Ledger.position">>
}

AllowedCapabilityCallers == {
  <<"parangsae-backtest", "holdout_read">>,
  <<"parangsae-execution", "network_order_submit">>
}

AllowedEffects == {
  <<"parangsae-backtest", "env">>,
  <<"parangsae-backtest", "fs_write">>,
  <<"parangsae-backtest", "process">>,
  <<"parangsae-collector", "fs_write">>,
  <<"parangsae-collector", "net">>,
  <<"parangsae-collector", "process">>,
  <<"parangsae-eval", "env">>,
  <<"parangsae-eval", "fs_write">>,
  <<"parangsae-eval", "process">>,
  <<"parangsae-execution", "env">>,
  <<"parangsae-forward-ledger", "fs_write">>,
  <<"parangsae-paper-runners", "env">>,
  <<"parangsae-paper-runners", "fs_write">>,
  <<"parangsae-paper-runners", "net">>,
  <<"parangsae-paper-runners", "process">>,
  <<"parangsae-signals", "env">>,
  <<"parangsae-signals", "fs_write">>,
  <<"xtask", "env">>,
  <<"xtask", "fs_write">>,
  <<"xtask", "process">>
}

PathOwners == {
  <<".cargo/**", "Ops/Release">>,
  <<".cursor/**", "Ops/Release">>,
  <<".env.example", "Ops/Release">>,
  <<".github/**", "Ops/Release">>,
  <<".gitignore", "Ops/Release">>,
  <<"AGENTS.md", "Ops/Release">>,
  <<"Cargo.lock", "Ops/Release">>,
  <<"Cargo.toml", "Ops/Release">>,
  <<"README.md", "Ops/Release">>,
  <<"crates/backtest/**", "Backtest Builder">>,
  <<"crates/backtestkit/**", "Backtest Builder">>,
  <<"crates/collector/**", "Data Engineer">>,
  <<"crates/core/**", "Data Engineer">>,
  <<"crates/eval/**", "Quant Researcher">>,
  <<"crates/execution/**", "Execution Builder">>,
  <<"crates/forward-ledger/**", "Execution Builder">>,
  <<"crates/paper-runners/**", "Execution Builder">>,
  <<"crates/pit/**", "Data Engineer">>,
  <<"crates/regime/**", "Signal Builder">>,
  <<"crates/risk/**", "Risk/Portfolio">>,
  <<"crates/signals/**", "Signal Builder">>,
  <<"crates/strategies/**", "Signal Builder">>,
  <<"crates/sim/**", "Risk/Portfolio">>,
  <<"docs/**", "Quant Researcher">>,
  <<"fixtures/backtest/**", "Backtest Builder">>,
  <<"fixtures/instrument/**", "Data Engineer">>,
  <<"fixtures/vision/**", "Data Engineer">>,
  <<"research/**", "Quant Researcher">>,
  <<"spec/**", "Ops/Release">>,
  <<"specs/**", "Ops/Release">>,
  <<"specs/tla/execution/**", "Execution Builder">>,
  <<"specs/features/backtest_engine.feature", "Backtest Builder">>,
  <<"specs/features/collector/**", "Data Engineer">>,
  <<"specs/features/instrument_rules.feature", "Data Engineer">>,
  <<"specs/features/kline_integrity.feature", "Data Engineer">>,
  <<"specs/features/signals/**", "Signal Builder">>,
  <<"specs/features/risk/**", "Risk/Portfolio">>,
  <<"specs/features/paper_replay.feature", "Execution Builder">>,
  <<"tests/**", "Ops/Release">>,
  <<"xtask/**", "Ops/Release">>
}

WellFormed ==
  /\ \A dep \in AllowedDependencies : (
       dep[1] \in Modules /\ dep[2] \in Modules /\ dep[1] # dep[2])
  /\ \A w \in AllowedStateWriters : (
       w[1] \in Modules /\ Cardinality({ w2 \in AllowedStateWriters : w2[2] = w[2] }) = 1)
  /\ \A c \in AllowedCapabilityCallers : (
       c[1] \in Modules /\ c[2] \in Capabilities)
  /\ \A e \in AllowedEffects : (
       e[1] \in Modules /\ e[2] \in Effects)
  /\ FloatAllowed \subseteq Modules
  /\ \A p \in PathOwners : (p[2] \in Owners)
  /\ Effects = {"env", "fs_write", "net", "process"}

VARIABLE clock

Init == clock = 0

Next == (clock = 0 /\ clock' = 1) \/ (clock = 1 /\ clock' = 0)

Spec == Init /\ [][Next]_clock

=============================================================================
