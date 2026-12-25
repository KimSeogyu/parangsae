package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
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

func checkFactAvailWindow(facts []timeline.Fact, assetClass spec.AssetClass, hsRaw, heRaw string) error {
	hs, _ := timeline.ParseDate(hsRaw)
	he, _ := timeline.ParseDate(heRaw)
	calName := "24x7"
	switch assetClass {
	case spec.AssetKRXEquity:
		calName = "KRX"
	case spec.AssetUSEquity:
		calName = "NYSE"
	}
	cal, err := spec.CalendarByName(calName)
	if err != nil {
		return err
	}
	minUs, maxUs := cal.DayStartMicros(hs), cal.DayStartMicros(he.AddDays(1))-1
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
