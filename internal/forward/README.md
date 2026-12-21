# forward

## Overview

Package `forward` (`parangsae/internal/forward`) manages durable forward-paper JSONL ledgers, advisory-locked monotonic hypothesis trial logs with single-shot holdout seals, crash-safe atomic snapshot file writes, and repo-relative SHA-256 freeze manifests using integer fixed-point tick fields (`int64`) with zero floating-point arithmetic.

## Interface

- Sentinel errors: `ErrDuplicateDate`, `ErrCorruptLedger`, `ErrHashMismatch`, `ErrEmptyHypothesis`, `ErrInvalidEntry`, `ErrHoldoutAlreadyUsed`, `ErrPathOutsideRoot`, `ErrDuplicateSource` `[ledger.go:ErrDuplicateDate]` `[ledger.go:ErrCorruptLedger]` `[ledger.go:ErrHashMismatch]` `[ledger.go:ErrEmptyHypothesis]` `[ledger.go:ErrInvalidEntry]` `[ledger.go:ErrHoldoutAlreadyUsed]` `[ledger.go:ErrPathOutsideRoot]` `[ledger.go:ErrDuplicateSource]`
- `func WriteFileAtomic(path string, data []byte, perm os.FileMode) error` `[ledger.go:WriteFileAtomic]`
- `func SHA256File(path string) (string, error)` and `func SHA256Bytes(b []byte) string` `[ledger.go:SHA256File]` `[ledger.go:SHA256Bytes]`
- `type LedgerEntry struct { Date string; Strategy string; PreregSHA256 string; EquityTicks int64; CashTicks int64; Payload json.RawMessage }` `[ledger.go:LedgerEntry]`
- `func ReadLedger(path string) ([]LedgerEntry, error)` `[ledger.go:ReadLedger]`
- `func AppendIdempotent(path string, entry LedgerEntry) (bool, error)` `[ledger.go:AppendIdempotent]`
- `func WriteSnapshotIfAppended(snapshotPath string, data []byte, appended bool) error` `[ledger.go:WriteSnapshotIfAppended]`
- `type TrialRecord struct { TrialSeq int; HypothesisID string; PreregSHA256 string; DataSHA256 string; HoldoutSHA256 string; HoldoutUnlocked bool; Status string; Date string }` `[ledger.go:TrialRecord]`
- `func RecordTrial(path string, rec TrialRecord) (int, error)` and `func ReadTrials(path string) ([]TrialRecord, error)` `[ledger.go:RecordTrial]` `[ledger.go:ReadTrials]`
- `type FreezeManifest struct { PreregSHA256 string; LedgerSHA256 string; SnapshotSHA256 string; SourceHashes map[string]string }` and `func ComputeFreezeManifest(repoRoot, preregPath, ledgerPath, snapshotPath string, sourcePaths []string) (FreezeManifest, error)` `[ledger.go:FreezeManifest]` `[ledger.go:ComputeFreezeManifest]`

## Invariants

- Integer fixed-point schema: `LedgerEntry.EquityTicks` and `LedgerEntry.CashTicks` store raw `int64` ticks with zero floating-point fields, and JSON payload equality decodes numbers via `encoding/json.Decoder.UseNumber` to preserve exact 64-bit integer precision without `float64` conversion `[ledger.go:LedgerEntry]` `[ledger.go:canonicalJSONBytes]` `[ledger.go:canonicalJSONEqual]`.
- `WriteFileAtomic` writes to a sibling `.tmp-*` file inside `filepath.Dir(path)`, requires `Write`, `Sync`, `Chmod(perm)`, and `Close` to succeed strictly before `os.Rename(tmpName, path)` (removing the temporary file on any failure), and `fsync`s the parent directory via `syncDir(dir)` immediately after rename `[ledger.go:WriteFileAtomic]` `[ledger.go:syncDir]`.
- `ReadLedger` and `ReadTrials` return `(nil, nil)` when `os.ErrNotExist`, acquire `syscall.LOCK_SH` (retrying on `syscall.EINTR`) via `SyscallConn().Control`, require any non-empty file to end with `'\n'` (`ErrCorruptLedger` on torn non-newline tail), scan with a 4 MiB maximum token buffer (`maxJSONLLineBytes`), skip blank/whitespace lines, and wrap any malformed or oversized JSON line with `ErrCorruptLedger` `[ledger.go:flockFile]` `[ledger.go:checkTailAndRewind]` `[ledger.go:readJSONLLocked]` `[ledger.go:ReadLedger]` `[ledger.go:ReadTrials]`.
- `AppendIdempotent` implements exact 3-branch parity with `specs/tla/ManifestWrite.tla` (`Insert`, `Same`, `Clash`): it validates non-empty trimmed `Date` and `Strategy` plus valid JSON `Payload` (`ErrInvalidEntry`), opens `path` once (`os.O_CREATE|os.O_RDWR`, `0o600`) under `syscall.LOCK_EX`, verifies trailing `'\n'` and scans existing rows on that single descriptor, returns `(false, nil)` untouched on `Same(v)` (matching `(Strategy, Date)` with identical `PreregSHA256`, `EquityTicks`, `CashTicks`, and canonical JSON `Payload`), returns `(false, ErrDuplicateDate)` untouched on `Clash(v)` (`ConflictKeepsStored`, `StoredStable`), and appends + `f.Sync()` (+ `syncDir` when newly created at `size == 0`) returning `(true, nil)` on `Insert(v)`; `WriteSnapshotIfAppended` writes `snapshotPath` (`0o600`) via `WriteFileAtomic` iff `appended == true` `[ledger.go:AppendIdempotent]` `[ledger.go:WriteSnapshotIfAppended]`.
- `RecordTrial` rejects empty/whitespace `HypothesisID` (`ErrEmptyHypothesis`) and `HoldoutUnlocked == true` without non-empty trimmed `PreregSHA256` (`ErrInvalidEntry`), acquires `syscall.LOCK_EX` on a single `os.O_CREATE|os.O_RDWR` (`0o600`) descriptor, verifies trailing `'\n'` and scans existing trials (4 MiB buffer), rejects any `HoldoutUnlocked == true` claim with `ErrHoldoutAlreadyUsed` (leaving the file untouched) if any prior record has `(HoldoutUnlocked || strings.HasPrefix(Status, "HOLDOUT"))` matching either `HypothesisID` or non-empty `PreregSHA256`, and otherwise assigns monotonic `TrialSeq = len(existing) + 1`, appends, `f.Sync()`s (+ `syncDir` when `size == 0`), and returns `TrialSeq` `[ledger.go:RecordTrial]`.
- `SHA256File` and `SHA256Bytes` produce lowercase 64-character hex SHA-256 digests; `ComputeFreezeManifest` resolves `absRoot` from non-empty `repoRoot`, resolves each source path `absSP` relative to `absRoot` (rejecting paths or symlinks escaping `absRoot` with `ErrPathOutsideRoot` and duplicate normalized slash-separated repo-relative keys with `ErrDuplicateSource`), and hashes `preregPath`, `ledgerPath`, `snapshotPath`, and sorted repo-relative `sourcePaths` `[ledger.go:SHA256File]` `[ledger.go:SHA256Bytes]` `[ledger.go:ComputeFreezeManifest]`.

## Side Effects

- Creates parent directories (`0o755`), writes/fsyncs temporary files, sets permissions, atomically renames over targets, and `fsync`s parent directories on rename and initial JSONL file creation (`size == 0`) `[ledger.go:syncDir]` `[ledger.go:WriteFileAtomic]` `[ledger.go:appendLineLocked]` `[ledger.go:WriteSnapshotIfAppended]`.
- Acquires BSD advisory locks (`syscall.Flock` `LOCK_SH` / `LOCK_EX` / `LOCK_UN`) via `(*os.File).SyscallConn`, opens/creates/reads/appends (`os.O_CREATE|os.O_RDWR`, mode `0o600`) and `Sync()`s JSONL ledger and trial files, evaluates symlinks (`filepath.EvalSymlinks`), and streams files read-only for SHA-256 hashing `[ledger.go:flockFile]` `[ledger.go:ReadLedger]` `[ledger.go:AppendIdempotent]` `[ledger.go:RecordTrial]` `[ledger.go:ReadTrials]` `[ledger.go:SHA256File]` `[ledger.go:ComputeFreezeManifest]`.

## Verification

- Run: `./scripts/verify.sh`
