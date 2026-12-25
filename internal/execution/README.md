# internal/execution

Tier 3 live execution runtime, crash recovery, write-ahead log (WAL), OS realm isolation, KIS multi-sleeve subledgers, MTM kill-switch, and emergency flatten engine.

## Architecture & Boundary Rules

- Dependencies: `internal/fixed`, `internal/timeline`, `internal/spec`, `internal/ledger`, `internal/runtime`, `internal/forward` plus `golang.org/x/sys` (`local_ipc` and `fs_write` capabilities).
- Cross-OS syscalls: Unix peer credentials (`[peercred_linux.go:verifyUnixPeerUID]`, `[peercred_darwin.go:verifyUnixPeerUID]`) and disk free space checks (`[diskfree_linux.go:diskFreeBytes]`, `[diskfree_darwin.go:diskFreeBytes]`) build with `CGO_ENABLED=0` for both `linux/amd64` and `darwin/arm64`.
- All venue adapters enter through `[ports.go:ExecutionPort]`, `[ports.go:SignedOrderPort]`, `[ports.go:ScheduleCancelPort]`, `[ports.go:FeedEventSource]`, and `[ports.go:AlertSink]`.

## Realm Isolation, WAL-First, and Compaction

- One OS process owns one realm (`<env>/<venue>/<account>`) protected by `[realm.go:EnsureRealmDirs]`, `[realm.go:AcquireRealmLock]`, `[realm.go:CheckHedgeGroupRefAbsent]`, and an authenticated `realm.sock` listener (`[realm.go:StartRealmIPC]`, `[realm.go:CallRealmIPC]`).
- Disk capacity is verified via `[realm.go:CheckDiskFree]` before persisting `PRE_SUBMIT` for risk-increasing submits.
- Append-only framed JSONL WAL (`[framed_log.go:FramedLog]`, `[framed_log_scan.go:ReadFramedLogReadOnly]`) computes canonical CRC32C (`[framed_log.go:ComputeWALRecordCRC32C]`), truncates torn tails on open, and halts with `[ports.go:ErrCorruptWAL]` on mid-file corruption.
- WAL codecs (`[wal.go:EncodeFactWALRecord]`, `[wal.go:DecodeWALRecordToFact]`) persist market facts, control transitions, and all 12 `LEDGER_EVENT` kinds while filtering `baseline_cashflow_adjust` from venue downtime queries.
- Forensic replay (`[forensic_reader.go:OpenForensic]`, `[sleeve_replay.go:ReplayMultiSleeveForensic]`) replays committed WAL records post-snapshot to 0-ULP parity.
- Atomic snapshots (`[state.go:SaveSnapshotAtomic]`, `[state.go:LoadAndVerifySnapshot]`) and compaction (`[wal_compaction.go:ShouldCompact]`, `[wal_compaction.go:CompactSingleRealm]`, `[reducer_live_multi_compact.go:CompactMultiSleeve]`) execute C0->C1->C2 rotation, 14-day watermark pruning, 30-day gzip archival, and oldest anchor snapshot retention.

## Boot, Recovery (Step 1 -> 2 -> 3), and Safety

- `[reducer_live.go:RunLiveSingleRealm]` validates BINANCE single-`MarketType` realms (`spot` vs `perp`), forbids `BNB` base fee-pool collision and multi-quote conflicts on the same base, reconciles specs (`[spec_reconcile.go:ReconcileLiveSpecs]`), and verifies receipt compatibility (`[spec_reconcile.go:VerifyReceiptAndOnlineCompatibility]`, `[spec_reconcile.go:SessionMetaCache.EnsureDynamicSpecOK]`).
- Fresh realms verify flat broker state (`[reconcile_bootstrap.go:VerifyBrokerFlatWhenNotBootstrapping]`) or bootstrap via `[reconcile_bootstrap.go:BuildBootstrapFromBroker]`.
- Recovery replays WAL (`[wal_replay.go:replaySingleRealmStep1]`), reconciles unknown orders/unattributed KIS orders/downtime ledger events/balances/positions (`[reconcile.go:RunStep2Reconcile]`, `[reconcile_unknown.go:Step2Context.reconcileUnknownOrders]`, `[reconcile_ledger.go:Step2Context.reconcileDowntimeLedger]`, `[reconcile_verify.go:Step2Context.verifyBalancesAndPositions]`), runs backfill warmup (`[reducer_live_warmup.go:singleHost.runStep3AndStartWatchdog]`), and only then arms `[mtm_killswitch.go:Watchdog]` for mark-jump, feed/FX staleness, daily rollover, and MTM daily loss kill-switch (`[mtm_killswitch.go:Watchdog.EvaluateMTMBreach]`) plus external deposit capital-cap enforcement (`[spec_reconcile_cap.go:CheckExternalCashflowDepositCap]`).

## KIS Multi-Sleeve & Emergency Flatten

- `[reducer_live_multi.go:RunLiveMultiSleeve]` parses `--sleeves-config` (`[sleeve_subledger.go:ParseSleevesConfig]`) and initializes `[sleeve_subledger.go:MultiSleeveHost]` with isolated per-sleeve `RuntimeState`s backed by physical GL conservation including `"SYSTEM"` (`[sleeve_subledger.go:SystemSleeveID]`).
- `[sleeve_ca.go:MultiSleeveHost.applyCorpActionMultiSleeve]` and `[sleeve_ca_shares.go:MultiSleeveHost.applyShareCorpActionMultiSleeve]` handle corp actions `101..110` (`oldQty_SYSTEM > 0` inclusive) with floor/ceil residuals attributed to `"SYSTEM"`, while `[sleeve_alloc.go:MultiSleeveHost.applyAccountLedgerFact]` and `[sleeve_alloc_ledger.go:MultiSleeveHost.applyBorrowFeeMultiSleeve]` distribute settlements, borrow fees, interest, and `"external_cashflow"` (`"SYSTEM"`).
- `[sleeve_guard.go:CheckSleeveGuard]` and `[sleeve_queue.go:PendingDispatchQueue]` enforce cross-sleeve conflict checks and Rules 1-4 sequential `ODNO` serialization.
- `[emergency_flatten.go:RunEmergencyFlatten]` and `[emergency_flatten_online.go:executeStateFlatten]` execute reduce-only cancellation and tick-quantized IOC limit flattening via online `realm.sock` IPC or offline WAL-backed / `--force-venue-state` paths.

## Cross-Realm Risk Coordinator (Multi-Realm Hedge Groups)

- `[cross_realm_config.go:ParseHedgeGroupConfig]` validates `HedgeGroupConfigDoc` schemas, uniform non-`SYSTEM` `legs[].sleeve_id`, and rejects same-realm BINANCE Spot+Perp mixing.
- `[cross_realm_group.go:AcquireHedgeGroupLocks]` acquires `coordinator.lock` before sorted member `realm.lock`s, `[cross_realm_group.go:WriteHedgeGroupRef]` / `[cross_realm_group.go:ReadHedgeGroupRef]` bind member realms via `0600` `hedge_group.ref`, `[cross_realm_group.go:CheckHedgeGroupEmptyForBootstrap]` enforces clean bootstrap preconditions, and `[cross_realm_group.go:DissolveHedgeGroup]` verifies flat state and zero open/unknown orders before removing `hedge_group.ref`.
- `[cross_realm_host.go:RunLiveHedgeGroup]` runs one OS process owning the coordinator (`group.wal.jsonl` with `PARANGSAE_GROUP_WAL_V2`, `[cross_realm_wal.go:CompactHedgeGroup]`, `[spec_reconcile_group.go:VerifyHedgeGroupReceiptCompatibility]`) and all member `realm.sock` IPC endpoints (`[cross_realm_flatten.go:runGroupOfflineFlatten]`).
- `[cross_realm_coordinator.go:groupHost.evaluateCoordinator]` maintains the orthogonal 2-axis FSM (`entry_halted` orthogonal to `CoordIdle`..`CoordEscalated`), tracks `[cross_realm_dust.go:groupHost.syncSpotDustAfterPositionChange]` (`KnownBaseFeeDust`), runs pre-cancel barriers and `price_relax_steps` neutralization (`[cross_realm_actions.go:groupHost.enterNeutralizingUnderlying]`), proportional cross-underlying margin deleveraging (`[cross_realm_deleverage.go:groupHost.executeDeleverageStep]`), grace-expiry REST reconciliation & `max_group_daily_loss` (`[cross_realm_reconcile.go:groupHost.checkGroupRolloverAndDailyLoss]`), per-member daily rollover/MTM & external deposit capital-cap enforcement (`[cross_realm_safety.go:groupHost.runMemberDailyRolloverAndMTM]`, `[cross_realm_safety.go:groupHost.checkGroupCapitalCapOnDeposit]`), atomic single-batch `PRE_SUBMIT` (`[cross_realm_dispatch.go:groupHost.dispatchGroupIntents]`), and 0-ULP forensic replay (`[cross_realm_replay.go:ReplayMultiRealmForensic]`).
