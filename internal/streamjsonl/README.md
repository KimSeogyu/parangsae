# internal/streamjsonl

## Overview
The one schema and codec of canonical `.jsonl` streams. The command-line tool and the public package `data` both read and write streams through this package, so a field exists in one place. It works on readers and byte slices; opening and atomically writing files stays with the callers.

## Interface
- `Record` and its payloads (`[record.go:Record]`): one JSON object per line with exactly one payload. `Kind` is `"bar" | "disclosure" | "corp_action" | "fundamental" | "series" | "trade_tick" | "quote_l1" | "order_book_l2"` (`[fact.go:checkRecord]`). `Market` is `"KRX_KOSPI" | "KRX_KOSDAQ" | "KRX_ETF" | "US" | "CRYPTO_SPOT" | "CRYPTO_PERP"`; a bar needs it.
- `CorpAction.ActionKind` is `"SPLIT" | "CASH_DIVIDEND" | "RIGHTS_ENTITLEMENT" | "RIGHTS_EXERCISE" | "DELIST" | "TENDER_PRO_RATA" | "APPRAISAL_LOCK" | "APPRAISAL_SETTLE" | "SPIN_OFF"`. `CorpAction.Provenance` is `"" | "derived"`: `"derived"` marks KIS-factor-derived `KRX_ETF` `CASH_DIVIDEND` and synthesized `SPLIT` records, and any other value fails with `ledger.ErrInvalidAction` (`[corp_action.go:validateCorpActionParams]`).
- `Decode(r) (*timeline.Stream, string, error)`: reads a stream and returns the SHA-256 of the raw bytes. A failure of the reader itself is a `ReadError`; every other error is about the input (`[decode.go:Decode]`, `[decode.go:ReadError]`).
- `EncodeRecords(records) ([]byte, error)`: the writer of `collect`. It fills omitted timestamps, sorts by `(AvailableTs, EventTs, kindRank, Symbol, detailKey)` and checks every record like `Decode` does (`[record_encode.go:EncodeRecords]`).
- `EncodeStream(stream) ([]byte, error)`: the writer of `data.WriteStreamJSONL` and `import`. It writes the facts of a stream in their order and does not check them, except the symbol of a KRX bar. A `pit.DisclosureRecord` is `ErrUnsupportedFormat`, because it holds the parsed filing and no longer its text. `ledger.CorpAction` has no provenance, and fundamental and series facts have no market, so these optional fields are not written again (`[fact_encode.go:EncodeStream]`).

## Invariants
- Lines are read one window at a time with a limit of 160 MiB per line (`[decode.go:readBoundedJSONLLine]`), checked and parsed in parallel, and committed in file order, so the error names the earliest bad line as `line N: ...` whatever `GOMAXPROCS` is (`[pipeline.go:prepareItems]`). No line is skipped silently: unknown fields and trailing JSON are errors.
- A bar line in exactly the byte layout `collect` writes is read by `decodePlainBarLine` without `encoding/json`. Any other line, including every invalid one, goes to `encoding/json`, and a differential test holds the two to the same result (`[plain_bar.go:decodePlainBarLine]`).
- Omitted timestamps become `09:00 KST` or the US open for `"corp_action"`, `15:30 KST`, the US close or the last microsecond of the UTC day (crypto) for `"bar"`, and `18:00 KST` with `TimeSource = "estimated_eod_1800_kst"` for `"disclosure"` (`[record_encode.go:fillCanonicalTimestamps]`). Only `EncodeRecords` fills them; `Decode` refuses a line without them.
- Refused times: `EventTs <= 0`, `AvailableTs < EventTs`, `ReceivedTs < AvailableTs`, an event outside its `date` in the calendar of the market (KST, New York or UTC), and a US bar or corporate action before the session open, except intraday bars (`[fact.go:validateSessionTimestamps]`).
- Also refused: invalid OHLC bounds, invalid `rcept_no` (a disclosure whose KST event date or `rcept_no` prefix differs from `date`, or whose `supersedes` is not older), unknown or malformed disclosures, duplicate or cyclic `supersedes`, one that crosses symbols or families, and invalid corporate action parameters.
- Quarantine: a filing whose core fields the parser could not read (`ParsedDisclosure.Unread`) does not fail the file. It keeps its place in the stream, so it still supersedes the filing it amends, but its payload is `event.QuarantinedDisclosure{Family, RceptNo, UnreadFields}`, which no strategy acts on. A dash in the form is a stated zero, not an unread field. Tender filings without any readable field still fail with `malformed tender ... disclosure` (`[disclosure.go:parseDisclosure]`).
- The production files are part of `execution.CourtCodeVersion`, because they decide which facts the court sees.

## Side Effects
- None: no files, network, environment or global state.

## Verification
- Run: `go test -race ./internal/streamjsonl/...`
