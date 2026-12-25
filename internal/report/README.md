# report

## Overview

Package `report` (`github.com/KimSeogyu/parangsae/internal/report`) is a Tier 2 reporting package (`float_allowed` and `fs_write` in `spec/arch/policy.json`, importing only `internal/{court,eval,forward,runtime,spec,timeline,fixed}` and Go stdlib). It generates standalone offline HTML tearsheets, inline SVG equity/drawdown charts, monthly return heatmaps, top-1 underlying attribution tables, streaming benchmark curves, uncounted multi-strategy comparison reports, and atomic artifact writes.

## Interface

- `type CompareCandidate struct` describes one strategy candidate for side-by-side comparison `[compare.go:CompareCandidate]`.
- `type CompareRequest struct` configures a multi-strategy comparison run over a `forward.FactIteratorFactory` development manifest `[compare.go:CompareRequest]`.
- `type CompareRow struct` holds ranked metrics and the equity curve for one evaluated candidate `[compare.go:CompareRow]`.
- `type CompareReport struct` holds ranked candidate rows and the optional aligned benchmark curve `[compare.go:CompareReport]`.
- `type BenchmarkCurveRequest struct` configures streaming benchmark extraction from a manifest `[report.go:BenchmarkCurveRequest]`.
- `func RunCompare(ctx context.Context, req CompareRequest) (CompareReport, error)` evaluates candidates via `court.Judge` strictly in uncounted mode (`UnlockHoldout: false`), refusing canonical trial logs with `ErrCompareHoldoutForbidden` `[compare.go:RunCompare]` `[compare.go:ErrCompareHoldoutForbidden]`.
- `func FormatCompareTable(rep CompareReport) string` formats ranked comparison rows as an aligned ASCII table `[compare_render.go:FormatCompareTable]`.
- `func ExtractBenchmarkCurve(req BenchmarkCurveRequest) ([]timeline.EquityPoint, error)` streams `FactBar` / `FactSeries` observations from `forward.FactIteratorFactory` into bucketed benchmark curve points `[report.go:ExtractBenchmarkCurve]`.
- `func RenderInternalHTML(verdict court.Verdict, devCurve, benchCurve []timeline.EquityPoint) ([]byte, error)` renders a standalone offline HTML tearsheet with inline SVG charts, monthly heatmap, and top-1 attribution `[report.go:RenderInternalHTML]` `[attribution.go:computeTop1Attribution]` `[heatmap.go:computeMonthlyHeatmap]` `[svg.go:buildEquityChartSVG]`.
- `func WriteInternalHTMLFile(path string, verdict court.Verdict, devCurve, benchCurve []timeline.EquityPoint) error` renders and atomically writes an internal tearsheet HTML file `[report.go:WriteInternalHTMLFile]`.
- `func WriteCompareHTMLFile(path string, rep CompareReport) error` renders and atomically writes a comparison HTML report `[compare_render.go:WriteCompareHTMLFile]`.
- `func VerifyWritablePath(path string) error` delegates writable preflight validation to `forward.VerifyWritable` `[artifact_write.go:VerifyWritablePath]`.
- `func WriteArtifactFile(path string, data []byte) error` delegates atomic `0600` file writes (`0755` parent dirs) to `forward.WriteFileAtomic` `[artifact_write.go:WriteArtifactFile]`.

## Invariants

- **Offline Self-Contained Output**: Rendered tearsheet and comparison HTML documents embed all CSS and SVG inline, contain zero external URLs or `<script` tags, and never emit Go `html/template` `ZgotmplZ` sentinel strings `[template.go:tearsheetTmpl]` `[template.go:compareTmpl]`.
- **Uncounted Comparison Only**: `RunCompare` always passes `UnlockHoldout: false` to `court.Judge` and rejects any canonical `court.TrialLog` before opening streams or invoking strategies `[compare.go:validateCompareRequest]`.
- **64-Hex Provenance Formatting**: `shortDigest` renders pure 64-char hex digests truncated to 16 hex characters with `"..."` while preserving full digests in `<code title="...">` attributes `[provenance.go:shortDigest]`.
- **Strict Tier 2 Boundaries & Zero Comments**: All `*.go` and `*_test.go` files enforce zero comments and zero dependencies on `internal/ledger`, `internal/signal`, or `internal/storage/parquet`.

## Side Effects

- `RunCompare` reads development manifests via `forward.FactIteratorFactory` and may append to a non-canonical scratch trial log when configured `[compare.go:evaluateCompareCandidates]`.
- `WriteInternalHTMLFile`, `WriteCompareHTMLFile`, `WriteArtifactFile`, and `VerifyWritablePath` create parent directories, probe writability, or atomically write output files via `internal/forward` `[artifact_write.go:WriteArtifactFile]` `[artifact_write.go:VerifyWritablePath]`.

## Verification

- `CGO_ENABLED=0 go build ./internal/report`
- `python3 scripts/check_go_comments.py internal/report/*.go`
- `golangci-lint run ./internal/report`
- `deadcode -test ./internal/report`
- `go test -count=1 -race ./internal/report`
