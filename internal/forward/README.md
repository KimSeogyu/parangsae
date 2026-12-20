# forward

## Overview

Package `forward` (`parangsae/internal/forward`) manages durable forward-paper JSONL ledgers, monotonic hypothesis trial logs, crash-safe atomic snapshot file writes, and SHA-256 freeze manifests using integer fixed-point tick fields (`int64`) with zero floating-point arithmetic.

## Interface

- Sentinel errors: `ErrDuplicateDate`, `ErrCorruptLedger`, `ErrHashMismatch`, `ErrEmptyHypothesis` `[ledger.go:ErrDuplicateDate]` `[ledger.go:ErrCorruptLedger]` `[ledger.go:ErrHashMismatch]` `[ledger.go:ErrEmptyHypothesis]`
- `func WriteFileAtomic(path string, data []byte, perm os.FileMode) error` `[ledger.go:WriteFileAtomic]`
- `func SHA256File(path string) (string, error)` and `func SHA256Bytes(b []byte) string` `[ledger.go:SHA256File]` `[ledger.go:SHA256Bytes]`
- `type LedgerEntry struct { Date string; Strategy string; PreregSHA256 string; EquityTicks int64; CashTicks int64; Payload json.RawMessage }` `[ledger.go:LedgerEntry]`
- `func ReadLedger(path string) ([]LedgerEntry, error)` `[ledger.go:ReadLedger]`
- `func AppendIdempotent(path string, entry LedgerEntry) (bool, error)` `[ledger.go:AppendIdempotent]`
- `func WriteSnapshotIfAppended(snapshotPath string, data []byte, appended bool) error` `[ledger.go:WriteSnapshotIfAppended]`
- `type TrialRecord struct { TrialSeq int; HypothesisID string; PreregSHA256 string; DataSHA256 string; Status string; Date string }` `[ledger.go:TrialRecord]`
- `func RecordTrial(path string, rec TrialRecord) (int, error)` and `func ReadTrials(path string) ([]TrialRecord, error)` `[ledger.go:RecordTrial]` `[ledger.go:ReadTrials]`
- `type FreezeManifest struct { PreregSHA256 string; LedgerSHA256 string; SnapshotSHA256 string; SourceHashes map[string]string }` and `func ComputeFreezeManifest(preregPath, ledgerPath, snapshotPath string, sourcePaths []string) (FreezeManifest, error)` `[ledger.go:FreezeManifest]` `[ledger.go:ComputeFreezeManifest]`

## Invariants

- Integer fixed-point schema: `LedgerEntry.EquityTicks` and `LedgerEntry.CashTicks` store raw `int64` ticks with zero floating-point fields `[ledger.go:LedgerEntry]`.
- `WriteFileAtomic` writes to a sibling `.tmp-*` file inside `filepath.Dir(path)` and requires `Write`, `Sync`, `Chmod(perm)`, and `Close` to succeed strictly before `os.Rename(tmpName, path)`, removing the temporary file on any failure `[ledger.go:WriteFileAtomic]`.
- `ReadLedger` and `ReadTrials` return `(nil, nil)` when `os.ErrNotExist`, skip blank/whitespace lines, and wrap any malformed JSON line with `ErrCorruptLedger` (`ReadLedger` configures a 4 MiB maximum scanner token buffer) `[ledger.go:ReadLedger]` `[ledger.go:ReadTrials]`.
- `AppendIdempotent` enforces `(Date, Strategy)` uniqueness by reading existing entries first and returning `(false, nil)` without touching disk if a matching `(Date, Strategy)` entry already exists; `WriteSnapshotIfAppended` writes `snapshotPath` (`0o600`) via `WriteFileAtomic` if and only if `appended == true` `[ledger.go:AppendIdempotent]` `[ledger.go:WriteSnapshotIfAppended]`.
- `RecordTrial` rejects empty/whitespace `HypothesisID` with `ErrEmptyHypothesis`, assigns monotonic 1-based `TrialSeq = len(existing) + 1` from `ReadTrials(path)`, and fsyncs the appended JSONL record before returning `TrialSeq` `[ledger.go:RecordTrial]`.
- `SHA256File` and `SHA256Bytes` produce lowercase 64-character hex SHA-256 digests; `ComputeFreezeManifest` hashes `preregPath`, `ledgerPath`, `snapshotPath`, and a lexicographically sorted copy of `sourcePaths` keyed by `filepath.Base(sp)` `[ledger.go:SHA256File]` `[ledger.go:SHA256Bytes]` `[ledger.go:ComputeFreezeManifest]`.

## Side Effects

- Creates parent directories (`0o755`), writes/fsyncs temporary files, sets permissions, and atomically renames over targets on the local filesystem `[ledger.go:WriteFileAtomic]` `[ledger.go:WriteSnapshotIfAppended]`.
- Opens, reads, creates, appends (`os.O_CREATE|os.O_APPEND|os.O_WRONLY`, mode `0o600`), and `Sync()`s JSONL ledger and trial files, and streams files read-only for SHA-256 hashing `[ledger.go:ReadLedger]` `[ledger.go:AppendIdempotent]` `[ledger.go:RecordTrial]` `[ledger.go:ReadTrials]` `[ledger.go:SHA256File]` `[ledger.go:ComputeFreezeManifest]`.

## Verification

- Run: `go test -race ./internal/forward/...`
