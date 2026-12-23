--------------------------- MODULE ArchitecturePolicy ---------------------------
\* Architecture policy for the Go parangsae modular monolith.
\* This file is the single normative source parsed by internal/archcheck and checked by TLC.

EXTENDS FiniteSets

Modules == {
  "internal/fixed",
  "internal/timeline",
  "internal/instrument",
  "internal/pit",
  "internal/event",
  "internal/ledger",
  "internal/execution",
  "internal/engine",
  "internal/court",
  "internal/eval",
  "internal/sleeves",
  "internal/forward",
  "internal/secrets",
  "internal/ingest",
  "internal/broker",
  "internal/archcheck",
  "fixed",
  "timeline",
  "instrument",
  "strategy",
  "data",
  "engine",
  "court",
  "report",
  "broker",
  "examples",
  "benchmarks",
  "cmd"
}

Effects == {"env", "fs_write", "net", "process"}

Capabilities == {"holdout_read", "live_order_submit"}

FloatAllowed == {
  "internal/court",
  "internal/eval",
  "internal/sleeves",
  "strategy",
  "court",
  "report",
  "examples",
  "benchmarks"
}

AllowedDependencies == {
  <<"internal/timeline", "internal/fixed">>,
  <<"internal/instrument", "internal/fixed">>,
  <<"internal/instrument", "internal/timeline">>,
  <<"internal/pit", "internal/fixed">>,
  <<"internal/pit", "internal/timeline">>,
  <<"internal/pit", "internal/instrument">>,
  <<"internal/event", "internal/fixed">>,
  <<"internal/event", "internal/timeline">>,
  <<"internal/event", "internal/instrument">>,
  <<"internal/event", "internal/pit">>,
  <<"internal/ledger", "internal/fixed">>,
  <<"internal/ledger", "internal/timeline">>,
  <<"internal/ledger", "internal/instrument">>,
  <<"internal/execution", "internal/fixed">>,
  <<"internal/execution", "internal/timeline">>,
  <<"internal/execution", "internal/instrument">>,
  <<"internal/execution", "internal/ledger">>,
  <<"internal/engine", "internal/fixed">>,
  <<"internal/engine", "internal/timeline">>,
  <<"internal/engine", "internal/instrument">>,
  <<"internal/engine", "internal/pit">>,
  <<"internal/engine", "internal/event">>,
  <<"internal/engine", "internal/ledger">>,
  <<"internal/engine", "internal/execution">>,
  <<"internal/court", "internal/fixed">>,
  <<"internal/court", "internal/timeline">>,
  <<"internal/court", "internal/instrument">>,
  <<"internal/court", "internal/pit">>,
  <<"internal/court", "internal/event">>,
  <<"internal/court", "internal/ledger">>,
  <<"internal/court", "internal/execution">>,
  <<"internal/court", "internal/engine">>,
  <<"internal/court", "internal/eval">>,
  <<"internal/court", "internal/forward">>,
  <<"internal/eval", "internal/fixed">>,
  <<"internal/eval", "internal/timeline">>,
  <<"internal/sleeves", "internal/fixed">>,
  <<"internal/sleeves", "internal/timeline">>,
  <<"internal/sleeves", "internal/instrument">>,
  <<"internal/sleeves", "internal/pit">>,
  <<"internal/sleeves", "internal/eval">>,
  <<"internal/sleeves", "internal/forward">>,
  <<"internal/sleeves", "internal/ingest">>,
  <<"internal/forward", "internal/fixed">>,
  <<"internal/forward", "internal/timeline">>,
  <<"internal/ingest", "internal/fixed">>,
  <<"internal/ingest", "internal/timeline">>,
  <<"internal/ingest", "internal/instrument">>,
  <<"internal/ingest", "internal/pit">>,
  <<"internal/ingest", "internal/event">>,
  <<"internal/ingest", "internal/forward">>,
  <<"internal/ingest", "internal/secrets">>,
  <<"internal/broker", "internal/fixed">>,
  <<"internal/broker", "internal/timeline">>,
  <<"internal/broker", "internal/instrument">>,
  <<"internal/broker", "internal/pit">>,
  <<"internal/broker", "internal/ledger">>,
  <<"internal/broker", "internal/execution">>,
  <<"internal/broker", "internal/forward">>,
  <<"internal/broker", "internal/secrets">>,
  <<"fixed", "internal/fixed">>,
  <<"timeline", "fixed">>,
  <<"timeline", "internal/fixed">>,
  <<"timeline", "internal/timeline">>,
  <<"instrument", "fixed">>,
  <<"instrument", "timeline">>,
  <<"instrument", "internal/fixed">>,
  <<"instrument", "internal/timeline">>,
  <<"instrument", "internal/instrument">>,
  <<"strategy", "fixed">>,
  <<"strategy", "timeline">>,
  <<"strategy", "instrument">>,
  <<"strategy", "internal/fixed">>,
  <<"strategy", "internal/timeline">>,
  <<"strategy", "internal/instrument">>,
  <<"strategy", "internal/execution">>,
  <<"strategy", "internal/ledger">>,
  <<"strategy", "internal/pit">>,
  <<"data", "fixed">>,
  <<"data", "timeline">>,
  <<"data", "instrument">>,
  <<"data", "internal/fixed">>,
  <<"data", "internal/timeline">>,
  <<"data", "internal/instrument">>,
  <<"data", "internal/pit">>,
  <<"data", "internal/ledger">>,
  <<"data", "internal/ingest">>,
  <<"data", "internal/forward">>,
  <<"engine", "fixed">>,
  <<"engine", "timeline">>,
  <<"engine", "instrument">>,
  <<"engine", "strategy">>,
  <<"engine", "internal/fixed">>,
  <<"engine", "internal/timeline">>,
  <<"engine", "internal/instrument">>,
  <<"engine", "internal/pit">>,
  <<"engine", "internal/event">>,
  <<"engine", "internal/ledger">>,
  <<"engine", "internal/execution">>,
  <<"engine", "internal/engine">>,
  <<"court", "fixed">>,
  <<"court", "timeline">>,
  <<"court", "instrument">>,
  <<"court", "strategy">>,
  <<"court", "engine">>,
  <<"court", "internal/fixed">>,
  <<"court", "internal/timeline">>,
  <<"court", "internal/instrument">>,
  <<"court", "internal/pit">>,
  <<"court", "internal/ledger">>,
  <<"court", "internal/execution">>,
  <<"court", "internal/engine">>,
  <<"court", "internal/eval">>,
  <<"court", "internal/forward">>,
  <<"court", "internal/court">>,
  <<"report", "fixed">>,
  <<"report", "timeline">>,
  <<"report", "instrument">>,
  <<"report", "engine">>,
  <<"report", "court">>,
  <<"report", "internal/fixed">>,
  <<"report", "internal/timeline">>,
  <<"report", "internal/pit">>,
  <<"report", "internal/eval">>,
  <<"report", "internal/engine">>,
  <<"report", "internal/court">>,
  <<"report", "internal/ledger">>,
  <<"report", "internal/forward">>,
  <<"broker", "fixed">>,
  <<"broker", "timeline">>,
  <<"broker", "instrument">>,
  <<"broker", "internal/fixed">>,
  <<"broker", "internal/timeline">>,
  <<"broker", "internal/instrument">>,
  <<"broker", "internal/ledger">>,
  <<"broker", "internal/execution">>,
  <<"broker", "internal/secrets">>,
  <<"broker", "internal/broker">>,
  <<"examples", "fixed">>,
  <<"examples", "timeline">>,
  <<"examples", "instrument">>,
  <<"examples", "strategy">>,
  <<"examples", "data">>,
  <<"examples", "engine">>,
  <<"examples", "court">>,
  <<"examples", "report">>,
  <<"examples", "broker">>,
  <<"benchmarks", "fixed">>,
  <<"benchmarks", "timeline">>,
  <<"benchmarks", "instrument">>,
  <<"benchmarks", "strategy">>,
  <<"benchmarks", "data">>,
  <<"benchmarks", "engine">>,
  <<"benchmarks", "court">>,
  <<"benchmarks", "report">>,
  <<"cmd", "fixed">>,
  <<"cmd", "timeline">>,
  <<"cmd", "instrument">>,
  <<"cmd", "strategy">>,
  <<"cmd", "data">>,
  <<"cmd", "engine">>,
  <<"cmd", "court">>,
  <<"cmd", "report">>,
  <<"cmd", "broker">>,
  <<"cmd", "internal/fixed">>,
  <<"cmd", "internal/timeline">>,
  <<"cmd", "internal/instrument">>,
  <<"cmd", "internal/pit">>,
  <<"cmd", "internal/event">>,
  <<"cmd", "internal/ledger">>,
  <<"cmd", "internal/execution">>,
  <<"cmd", "internal/engine">>,
  <<"cmd", "internal/court">>,
  <<"cmd", "internal/eval">>,
  <<"cmd", "internal/sleeves">>,
  <<"cmd", "internal/forward">>,
  <<"cmd", "internal/secrets">>,
  <<"cmd", "internal/ingest">>,
  <<"cmd", "internal/broker">>
}

AllowedEffects == {
  <<"internal/execution", "fs_write">>,
  <<"internal/forward", "fs_write">>,
  <<"internal/sleeves", "fs_write">>,
  <<"internal/sleeves", "net">>,
  <<"internal/secrets", "env">>,
  <<"internal/ingest", "fs_write">>,
  <<"internal/ingest", "net">>,
  <<"internal/broker", "net">>,
  <<"data", "net">>,
  <<"data", "fs_write">>,
  <<"report", "fs_write">>,
  <<"cmd", "fs_write">>,
  <<"cmd", "net">>
}

AllowedCapabilityCallers == {
  <<"internal/court", "holdout_read">>,
  <<"internal/engine", "holdout_read">>,
  <<"internal/broker", "live_order_submit">>
}

DirectDeps(S) ==
  { dep[2] : dep \in { d \in AllowedDependencies : d[1] \in S } }

RECURSIVE TransitiveClosure(_)
TransitiveClosure(frontier) ==
  LET expanded == frontier \cup DirectDeps(frontier)
  IN IF expanded = frontier THEN frontier
     ELSE TransitiveClosure(expanded)

TransitiveDeps(m) == TransitiveClosure(DirectDeps({m}))

IsAcyclic == \A m \in Modules : m \notin TransitiveDeps(m)

WellFormed ==
  /\ \A dep \in AllowedDependencies : (
       dep[1] \in Modules /\ dep[2] \in Modules /\ dep[1] # dep[2])
  /\ IsAcyclic
  /\ \A e \in AllowedEffects : (
       e[1] \in Modules /\ e[2] \in Effects)
  /\ \A c \in AllowedCapabilityCallers : (
       c[1] \in Modules /\ c[2] \in Capabilities)
  /\ FloatAllowed \subseteq Modules
  /\ Effects = {"env", "fs_write", "net", "process"}
  /\ ~\E m \in Modules : <<m, "process">> \in AllowedEffects
  /\ \A m \in Modules : <<m, "env">> \in AllowedEffects => m = "internal/secrets"

VARIABLE clock

Init == clock = 0

Next == (clock = 0 /\ clock' = 1) \/ (clock = 1 /\ clock' = 0)

Spec == Init /\ [][Next]_clock

=============================================================================
