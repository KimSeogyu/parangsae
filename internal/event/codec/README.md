# internal/event/codec

## Overview
Fan-in disclosure codec package importing `internal/event`, all seven disclosure parser families (`buyback`, `contract`, `governance`, `mezzanine`, `ownership`, `rights`, `tender`), `internal/spec`, and `internal/timeline` without circular dependencies or mutable package-level globals.

## Interface
- `DisclosureFamily(reportName string) (event.Family, bool)` (`[codec.go:DisclosureFamily]`): Matches a disclosure report title against the seven supported parsers (`tender`, `rights`, `buyback`, `contract`, `ownership`, `mezzanine`, `governance`), rejecting `[첨부정정]` attachment-only amendments.
- `ParseDisclosure(in event.DisclosureInput) (event.ParsedDisclosure, error)` (`[codec.go:ParseDisclosure]`): Dispatches to the matching family parser and rejects malformed `tender.OfferDoc` / `tender.ResultDoc` payloads (`[codec.go:ErrInvalidDisclosure]`) or unsupported report titles (`[codec.go:ErrUnsupportedDisclosureFamily]`).
- `ToDisclosureFact(d event.ParsedDisclosure, key uint32, cal spec.Calendar, seq uint64) (timeline.Fact, error)` (`[codec.go:ToDisclosureFact]`): Anchors `SourceAvailable` to `cal.SessionCloseMicros(d.EventDate)` when `d.AvailableTs == 0`, clamps `SourceEvent <= SourceAvailable`, encodes `d.StreamPayload()` (`[../quarantine.go:ParsedDisclosure.StreamPayload]`), and builds an immutable `timeline.FactDisclosure`.
- `ValidateSupersedesChain(docs []event.ParsedDisclosure) error` (`[codec.go:ValidateSupersedesChain]`): Rejects empty/duplicate `rcept_no`, self-references, reverse-order `supersedes > rcept_no`, cycles, cross-symbol or cross-family links, and acausal timestamps (`[codec.go:ErrInvalidSupersedesChain]`).
- `EncodeDisclosure(detail event.DisclosureDetail) (subKind uint16, rawJSON []byte, err error)` & `DecodeDisclosure(meta timeline.DisclosureMeta, rawJSON []byte) (event.DisclosureDetail, error)` (`[codec.go:EncodeDisclosure]`, `[codec.go:DecodeDisclosure]`): Canonical JSON serialization and strict `DisallowUnknownFields` decoding across `sub_kind` codes `1..7`, `9`, `10` (`[codec.go:SubKindTenderOffer]`, `[codec.go:SubKindTenderResult]`, `[codec.go:SubKindQuarantined]`), failing closed with `[codec.go:ErrUnsupportedDisclosureFamily]` for reserved `SubKindAdmin` (`8`) (`[codec.go:SubKindAdmin]`) and unknown families.

## Invariants
- Pure fixed-point and effect-free boundary: `internal/event/codec` forbids `float32`/`float64`, `unsafe`, `reflect`, wall clocks, and all `"env"`, `"fs_write"`, `"market_net"`, `"exec_net"`, and `"process"` effects.
- Unread core fields serialize strictly as `[../quarantine.go:QuarantinedDisclosure]` under `SubKindQuarantined` (`10`) with sorted, deduplicated `UnreadFields []string`.

## Side Effects
- None (pure in-memory parsing, JSON coding, and `timeline.Fact` construction).

## Verification
- Run: `go test -count=1 -race ./internal/event/codec`
