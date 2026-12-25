package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ingest/binancevision"
	ingestcsv "github.com/KimSeogyu/parangsae/internal/ingest/csv"
	"github.com/KimSeogyu/parangsae/internal/ingest/yahoo"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type importFlags struct {
	source, assetClass, venue, marketType, board, symbol    string
	inputPath, indexInputPath, inputsManifest               string
	fromRaw, toRaw, yahooBaseURL, interval                  string
	split, holdoutStart, holdoutEnd, specDir, outDir, mfOut string
	set                                                     map[string]bool
}

type importPlan struct {
	reg     *spec.Registry
	barIV   string
	entries []importInputSpec
}

func runImport(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	f, err := parseImportFlags(args)
	if err != nil {
		return flagExitCode(err)
	}
	plan, ok := prepareImport(f, logger)
	if !ok {
		return 2
	}
	facts, meta, err := executeImportPlan(f, plan)
	if err != nil {
		logger.Error("import failed", "err", err)
		if errors.Is(err, parquet.ErrManifestMetaMismatch) {
			return 2
		}
		return 1
	}
	raw, _ := json.MarshalIndent(struct {
		Status, Source, Manifest, SHA256 string
		Facts                            int
	}{"ok", strings.TrimSpace(f.source), f.manifestPath(), meta.ManifestSHA256, len(facts)}, "", "  ")
	fmt.Println(string(raw))
	return 0
}

func (f importFlags) manifestPath() string {
	if s := strings.TrimSpace(f.mfOut); s != "" {
		return s
	}
	return filepath.Join(strings.TrimSpace(f.outDir), "manifest.json")
}

func parseImportFlags(args []string) (importFlags, error) {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	var f importFlags
	fs.StringVar(&f.source, "source", "", "source: csv|yahoo-csv|yahoo-fetch|binance-kline|binance-funding|binance-mark-index|mark-index-csv|funding-csv|fx-csv|universe-status-csv")
	fs.StringVar(&f.assetClass, "asset-class", "", "required asset class")
	fs.StringVar(&f.venue, "venue", "", "venue ID")
	fs.StringVar(&f.marketType, "market-type", "", "market type: equity|etf|spot|perp")
	fs.StringVar(&f.board, "board", "", "board: KOSPI|KOSDAQ|ETF|SPOT|PERP|US")
	fs.StringVar(&f.symbol, "symbol", "", "native symbol")
	fs.StringVar(&f.inputPath, "input", "", "input file path")
	fs.StringVar(&f.indexInputPath, "index-input", "", "index price klines CSV path")
	fs.StringVar(&f.inputsManifest, "inputs-manifest", "", "JSON batch inputs manifest path")
	fs.StringVar(&f.fromRaw, "from", "", "start date (YYYY-MM-DD)")
	fs.StringVar(&f.toRaw, "to", "", "end date (YYYY-MM-DD)")
	fs.StringVar(&f.yahooBaseURL, "yahoo-base-url", "", "Yahoo Finance base URL override")
	fs.StringVar(&f.interval, "interval", "1d", "bar interval: 1m|5m|15m|1h|1d")
	fs.StringVar(&f.split, "split", "dev", "dataset split: dev|holdout")
	fs.StringVar(&f.holdoutStart, "holdout-start", "", "holdout start date (YYYY-MM-DD)")
	fs.StringVar(&f.holdoutEnd, "holdout-end", "", "holdout end date (YYYY-MM-DD)")
	fs.StringVar(&f.specDir, "spec-dir", "spec/markets", "market specification directory")
	fs.StringVar(&f.outDir, "out-dir", "", "required Parquet dataset output directory")
	fs.StringVar(&f.mfOut, "manifest-out", "", "optional manifest path")
	if err := parseFlagsOnly(fs, args); err != nil {
		return importFlags{}, err
	}
	f.set = make(map[string]bool)
	fs.Visit(func(fl *flag.Flag) { f.set[fl.Name] = true })
	return f, nil
}

func importInputPaths(f importFlags, entries []importInputSpec) []court.FlagPath {
	inputs := []court.FlagPath{{Flag: "--inputs-manifest", Path: f.inputsManifest}}
	for _, e := range entries {
		inputs = append(inputs, court.FlagPath{Flag: "--input", Path: e.Input}, court.FlagPath{Flag: "--index-input", Path: e.IndexInput})
	}
	return inputs
}

func prepareImport(f importFlags, logger *slog.Logger) (importPlan, bool) {
	if !spec.AssetClass(strings.TrimSpace(f.assetClass)).Valid() || strings.TrimSpace(f.outDir) == "" || !validSplitHoldoutBounds(f.split, f.holdoutStart, f.holdoutEnd) {
		logger.Error("invalid --asset-class, --out-dir, or --split/--holdout bounds")
		return importPlan{}, false
	}
	reg, err := loadCLIRegistry(f.specDir, f.set["spec-dir"])
	if err != nil {
		logger.Error("load spec registry failed", "err", err)
		return importPlan{}, false
	}
	barIV, entries, ok := resolveImportPlan(f, logger)
	if !ok || !verifyDatasetIO(f.outDir, f.manifestPath(), importInputPaths(f, entries), logger) {
		return importPlan{}, false
	}
	return importPlan{reg: reg, barIV: barIV, entries: entries}, true
}

func resolveImportPlan(f importFlags, logger *slog.Logger) (string, []importInputSpec, bool) {
	if strings.TrimSpace(f.inputsManifest) != "" {
		return loadBatchImportPlan(f, logger)
	}
	iv := ""
	if f.set["interval"] {
		if iv = strings.TrimSpace(f.interval); !isValidImportIV(iv) {
			logger.Error("invalid --interval", "interval", f.interval)
			return "", nil, false
		}
	}
	entry := importInputSpec{Source: strings.TrimSpace(f.source), Venue: strings.TrimSpace(f.venue), MarketType: strings.TrimSpace(f.marketType), Board: strings.TrimSpace(f.board), Symbol: strings.TrimSpace(f.symbol), Input: strings.TrimSpace(f.inputPath), IndexInput: strings.TrimSpace(f.indexInputPath), Interval: iv, From: strings.TrimSpace(f.fromRaw), To: strings.TrimSpace(f.toRaw), YahooBaseURL: strings.TrimSpace(f.yahooBaseURL), ExplicitIV: f.set["interval"]}
	if err := validateImportEntry(&entry); err != nil {
		logger.Error("invalid import flags", "err", err)
		return "", nil, false
	}
	return iv, []importInputSpec{entry}, true
}

func loadBatchImportPlan(f importFlags, logger *slog.Logger) (string, []importInputSpec, bool) {
	for _, k := range []string{"source", "venue", "market-type", "board", "symbol", "input", "index-input", "interval", "from", "to", "yahoo-base-url"} {
		if f.set[k] {
			logger.Error("--inputs-manifest cannot combine with --" + k)
			return "", nil, false
		}
	}
	raw, err := os.ReadFile(f.inputsManifest)
	if err != nil {
		logger.Error("read --inputs-manifest failed", "err", err)
		return "", nil, false
	}
	var doc importManifestDoc
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil || !isValidImportIV(doc.BarInterval) || len(doc.Inputs) == 0 {
		logger.Error("invalid --inputs-manifest", "err", err)
		return "", nil, false
	}
	for i := range doc.Inputs {
		if !normalizeBatchEntry(&doc.Inputs[i], doc.BarInterval) {
			logger.Error("invalid manifest entry", "index", i)
			return "", nil, false
		}
	}
	return doc.BarInterval, doc.Inputs, true
}

func normalizeBatchEntry(e *importInputSpec, barIV string) bool {
	if isBarImportSrc(e.Source) {
		if e.Interval == "" {
			e.Interval = barIV
		} else if e.Interval != barIV {
			return false
		}
		e.ExplicitIV = true
	} else if e.Interval != "" {
		return false
	}
	return validateImportEntry(e) == nil
}

func executeImportPlan(f importFlags, plan importPlan) ([]timeline.Fact, forward.ManifestMeta, error) {
	interner := spec.NewMutableInternerFrom(nil)
	barIV := plan.barIV
	var allFacts []timeline.Fact
	for _, e := range plan.entries {
		facts, detected, err := loadEntryFacts(e, plan.reg, interner)
		if err != nil {
			return nil, forward.ManifestMeta{}, err
		}
		if barIV == "" {
			barIV = detected
		} else if detected != "" && barIV != detected {
			return nil, forward.ManifestMeta{}, fmt.Errorf("interval mismatch: want %q, got %q", barIV, detected)
		}
		allFacts = append(allFacts, facts...)
	}
	if f.split == "holdout" {
		if err := checkFactAvailWindow(allFacts, spec.AssetClass(strings.TrimSpace(f.assetClass)), f.holdoutStart, f.holdoutEnd); err != nil {
			return nil, forward.ManifestMeta{}, err
		}
	}
	meta := parquet.WriteMeta{Split: f.split, BarInterval: barIV, AssetClass: spec.AssetClass(strings.TrimSpace(f.assetClass)), HoldoutStart: strings.TrimSpace(f.holdoutStart), HoldoutEnd: strings.TrimSpace(f.holdoutEnd), Interner: interner}
	committed, err := commitParquetDataset(f.outDir, f.manifestPath(), meta, allFacts)
	return allFacts, committed, err
}

func loadEntryFacts(e importInputSpec, reg *spec.Registry, interner spec.MutableInterner) ([]timeline.Fact, string, error) {
	if e.Source == "yahoo-fetch" {
		fromD, err1 := parseOptionalDate(e.From)
		toD, err2 := parseOptionalDate(e.To)
		if err := errors.Join(err1, err2); err != nil {
			return nil, "", err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		facts, err := yahoo.FetchDaily(ctx, yahoo.FetchConfig{Venue: spec.VenueID(e.Venue), Market: spec.MarketType(e.MarketType), Board: spec.Board(e.Board), Symbol: e.Symbol, From: fromD, To: toD, BaseURL: e.YahooBaseURL, Registry: reg, Interner: interner})
		return facts, "1d", err
	}
	fl, err := os.Open(e.Input)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = fl.Close() }()
	switch e.Source {
	case "csv", "yahoo-csv":
		req := ingestcsv.BarLoadRequest{Venue: spec.VenueID(e.Venue), Market: spec.MarketType(e.MarketType), Board: spec.Board(e.Board), DefaultSymbol: e.Symbol, ExpectedInterval: e.Interval, Registry: reg, Interner: interner}
		if e.Source == "yahoo-csv" {
			return yahoo.LoadCSV(fl, req)
		}
		return ingestcsv.LoadOHLCVCSV(fl, req)
	case "binance-kline", "binance-funding", "binance-mark-index":
		return loadBinanceImportFacts(fl, e, interner)
	case "mark-index-csv", "funding-csv":
		return loadCSVNonBarFacts(fl, e, interner)
	case "fx-csv", "universe-status-csv":
		if e.Source == "fx-csv" {
			facts, err := ingestcsv.LoadFXCSV(fl, interner)
			return facts, "", err
		}
		facts, err := ingestcsv.LoadUniverseStatusCSV(fl, interner)
		return facts, "", err
	default:
		return nil, "", fmt.Errorf("unsupported source %q", e.Source)
	}
}

func loadBinanceImportFacts(fl *os.File, e importInputSpec, interner spec.MutableInterner) ([]timeline.Fact, string, error) {
	switch e.Source {
	case "binance-kline":
		return binancevision.LoadKlines(fl, binancevision.KlineRequest{Market: spec.MarketType(e.MarketType), Board: spec.Board(e.Board), Symbol: e.Symbol, ExpectedInterval: e.Interval, Interner: interner})
	case "binance-funding":
		facts, err := binancevision.LoadFunding(fl, binancevision.FundingRequest{Board: spec.Board(e.Board), Symbol: e.Symbol, Interner: interner})
		return facts, "", err
	default:
		ixf, err := os.Open(e.IndexInput)
		if err != nil {
			return nil, "", err
		}
		defer func() { _ = ixf.Close() }()
		return binancevision.LoadMarkIndex(fl, ixf, binancevision.MarkIndexRequest{Board: spec.Board(e.Board), Symbol: e.Symbol, ExpectedInterval: e.Interval, Interner: interner})
	}
}

func loadCSVNonBarFacts(fl *os.File, e importInputSpec, interner spec.MutableInterner) ([]timeline.Fact, string, error) {
	id := spec.InstrumentID{VenueID: spec.VenueID(e.Venue), MarketType: spec.MarketType(e.MarketType), NativeSymbol: e.Symbol}
	if e.Source == "mark-index-csv" {
		facts, err := ingestcsv.LoadMarkIndexCSV(fl, ingestcsv.MarkIndexLoadRequest{Instrument: id, Board: spec.Board(e.Board), Interner: interner})
		return facts, "", err
	}
	facts, err := ingestcsv.LoadFundingCSV(fl, ingestcsv.FundingLoadRequest{Instrument: id, Board: spec.Board(e.Board), Interner: interner})
	return facts, "", err
}
