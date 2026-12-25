package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae"
	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printUsage()
		return 2
	}
	switch args[0] {
	case "collect":
		return runCollect(args[1:])
	case "court":
		return runCourtCLI(args[1:])
	case "live":
		return runLive(args[1:])
	case "emergency-flatten":
		return runEmergencyFlatten(args[1:])
	case "import":
		return runImport(args[1:])
	case "compare":
		return runCompare(args[1:])
	case "export-jsonl":
		return runExportJSONL(args[1:])
	case "-h", "--help", "help":
		printUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		printUsage()
		return 2
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, "usage: parangsae <collect|court|live|emergency-flatten|import|compare|export-jsonl> [flags]")
}

func parseOptionalDate(raw string) (timeline.Date, error) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return timeline.Date{}, nil
	}
	return timeline.ParseDate(raw)
}

func resolveSpecDirPath(specDir string, explicit bool) string {
	trimmed := strings.TrimSpace(specDir)
	if explicit || trimmed == "" {
		return trimmed
	}
	if st, err := os.Stat(trimmed); err == nil && st.IsDir() {
		return trimmed
	}
	cur, err := os.Getwd()
	if err != nil {
		return trimmed
	}
	for range 6 {
		cand := filepath.Join(cur, trimmed)
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return trimmed
}

func loadCLIRegistry(specDir string, explicit bool) (*spec.Registry, error) {
	if explicit {
		return spec.LoadRegistry(strings.TrimSpace(specDir))
	}
	resolved := resolveSpecDirPath(specDir, false)
	if st, err := os.Stat(resolved); err == nil && st.IsDir() {
		return spec.LoadRegistry(resolved)
	}
	fsys, err := parangsae.EmbeddedMarketsFS()
	if err != nil {
		return nil, err
	}
	return spec.LoadRegistryFS(fsys)
}

func validSplitHoldoutBounds(split, hsRaw, heRaw string) bool {
	if split == "dev" {
		return strings.TrimSpace(hsRaw) == "" && strings.TrimSpace(heRaw) == ""
	}
	if split != "holdout" {
		return false
	}
	hs, err1 := timeline.ParseDate(hsRaw)
	he, err2 := timeline.ParseDate(heRaw)
	return err1 == nil && err2 == nil && !he.Before(hs)
}

func verifyDatasetIO(outDir, mfOut string, inputs []court.FlagPath, logger *slog.Logger) bool {
	if filepath.Clean(mfOut) == filepath.Clean(outDir) {
		logger.Error("--manifest-out and --out-dir must not be equal")
		return false
	}
	for _, out := range []court.FlagPath{{Flag: "--out-dir", Path: outDir}, {Flag: "--manifest-out", Path: mfOut}} {
		if err := court.VerifyOutputPaths(court.TrialLog{}, []court.FlagPath{out}, inputs); err != nil {
			logger.Error("output path refused", "flag", out.Flag, "err", err)
			return false
		}
	}
	return true
}

func checkFactAvailWindow(facts []timeline.Fact, hsRaw, heRaw string) error {
	hs, _ := timeline.ParseDate(hsRaw)
	he, _ := timeline.ParseDate(heRaw)
	minUs, maxUs := hs.TimeUTC().UnixMicro(), he.AddDays(1).TimeUTC().UnixMicro()-1
	for _, fact := range facts {
		if fact.TS.SourceAvailable < minUs || fact.TS.SourceAvailable > maxUs {
			return fmt.Errorf("imported fact timestamp %d outside holdout window [%s..%s]", fact.TS.SourceAvailable, hs.ISO(), he.ISO())
		}
	}
	return nil
}

func commitParquetDataset(outDir, mfOut string, meta parquet.WriteMeta, facts []timeline.Fact) (forward.ManifestMeta, error) {
	_, statErr := os.Stat(mfOut)
	appendMode := statErr == nil
	if meta.BarInterval == "" && appendMode {
		fac := parquet.NewFactIteratorFactory()
		if ex, err := fac.InspectManifest(mfOut); err == nil {
			meta.BarInterval = ex.BarInterval
		}
		_ = fac.Close()
	}
	if meta.BarInterval == "" {
		meta.BarInterval = "1d"
	}
	bw, err := parquet.NewBucketWriter(outDir, mfOut, meta, appendMode)
	if err != nil {
		return forward.ManifestMeta{}, err
	}
	defer func() { _ = bw.Close() }()
	for _, fact := range facts {
		if err := bw.Add(fact); err != nil {
			return forward.ManifestMeta{}, err
		}
	}
	return bw.Commit()
}

func defaultBoardFor(v spec.VenueID, m spec.MarketType) string {
	switch {
	case v == spec.VenueIDUS:
		return string(spec.BoardUS)
	case v == spec.VenueIDBinance && m == spec.MarketSpot:
		return string(spec.BoardSPOT)
	case (v == spec.VenueIDBinance || v == spec.VenueIDHyperliquid) && m == spec.MarketPerp:
		return string(spec.BoardPERP)
	default:
		return ""
	}
}

type importManifestDoc struct {
	BarInterval string            `json:"bar_interval"`
	Inputs      []importInputSpec `json:"inputs"`
}

type importInputSpec struct {
	Source       string `json:"source"`
	Venue        string `json:"venue"`
	MarketType   string `json:"market_type"`
	Board        string `json:"board"`
	Symbol       string `json:"symbol"`
	Input        string `json:"input"`
	IndexInput   string `json:"index_input"`
	Interval     string `json:"interval"`
	From         string `json:"from"`
	To           string `json:"to"`
	YahooBaseURL string `json:"yahoo_base_url"`
	ExplicitIV   bool   `json:"-"`
}

func isValidImportIV(iv string) bool {
	return slices.Contains([]string{"1m", "5m", "15m", "1h", "1d"}, iv)
}

func isBarImportSrc(s string) bool {
	return slices.Contains([]string{"csv", "yahoo-csv", "yahoo-fetch", "binance-kline", "binance-mark-index"}, s)
}

func validateMetaOnlyImport(e *importInputSpec) (bool, error) {
	if e.Source != "fx-csv" && e.Source != "universe-status-csv" {
		return false, nil
	}
	hasInst := e.Venue != "" || e.MarketType != "" || e.Board != "" || e.Symbol != ""
	hasExtra := e.IndexInput != "" || e.From != "" || e.To != "" || e.YahooBaseURL != "" || e.ExplicitIV
	if hasInst || hasExtra || e.Input == "" {
		return true, fmt.Errorf("%s requires --input and forbids instrument/interval flags", e.Source)
	}
	return true, nil
}

func validateImportInputPaths(e *importInputSpec) error {
	if e.Source == "yahoo-fetch" {
		if e.Input != "" || e.IndexInput != "" || (e.ExplicitIV && e.Interval != "1d") {
			return errors.New("yahoo-fetch forbids --input/--index-input and requires 1d interval")
		}
		return nil
	}
	if e.Source == "binance-mark-index" && (e.Input == "" || e.IndexInput == "") {
		return errors.New("binance-mark-index requires both --input and --index-input")
	}
	if e.Source != "binance-mark-index" && (e.Input == "" || e.IndexInput != "" || e.From != "" || e.To != "" || e.YahooBaseURL != "") {
		return fmt.Errorf("%s requires --input and forbids --index-input/--from/--to/--yahoo-base-url", e.Source)
	}
	return nil
}

func validateBinanceImportEntry(e *importInputSpec) error {
	if !strings.HasPrefix(e.Source, "binance-") {
		return nil
	}
	if e.Venue == "" {
		e.Venue = string(spec.VenueIDBinance)
	}
	if e.Venue != string(spec.VenueIDBinance) || (e.MarketType != string(spec.MarketSpot) && e.MarketType != string(spec.MarketPerp)) {
		return fmt.Errorf("%s requires --venue=BINANCE and --market-type=spot|perp", e.Source)
	}
	if (e.Source == "binance-funding" || e.Source == "binance-mark-index") && e.MarketType != string(spec.MarketPerp) {
		return fmt.Errorf("%s requires --market-type=perp", e.Source)
	}
	return nil
}

func validateImportEntry(e *importInputSpec) error {
	if handled, err := validateMetaOnlyImport(e); handled {
		return err
	}
	if !isBarImportSrc(e.Source) && (e.Source != "binance-funding" || e.ExplicitIV) {
		return fmt.Errorf("invalid source/interval %q / %q", e.Source, e.Interval)
	}
	if err := validateBinanceImportEntry(e); err != nil {
		return err
	}
	if e.Board == "" {
		e.Board = defaultBoardFor(spec.VenueID(e.Venue), spec.MarketType(e.MarketType))
	}
	id := spec.InstrumentID{VenueID: spec.VenueID(e.Venue), MarketType: spec.MarketType(e.MarketType), NativeSymbol: e.Symbol}
	if err := id.Validate(); err != nil || !spec.Board(e.Board).Valid() {
		return fmt.Errorf("invalid instrument target %s:%s:%s (%s)", e.Venue, e.MarketType, e.Symbol, e.Board)
	}
	return validateImportInputPaths(e)
}
