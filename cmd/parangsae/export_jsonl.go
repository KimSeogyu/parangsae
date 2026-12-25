package main

import (
	"flag"
	"log/slog"
	"os"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type exportJSONLFlags struct {
	manifestPath string
	fromDate     string
	toDate       string
	outPath      string
}

func runExportJSONL(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	cf, code := parseExportJSONLFlags(args, logger)
	if code >= 0 {
		return code
	}
	filter, ok := buildExportJSONLFilter(cf, logger)
	if !ok {
		return 2
	}
	fac := parquet.NewFactIteratorFactory()
	defer func() { _ = fac.Close() }()
	meta, err := fac.InspectManifest(cf.manifestPath)
	if err != nil {
		logger.Error("inspect manifest failed", "manifest", cf.manifestPath, "err", err)
		return 1
	}
	if meta.Split != "dev" {
		logger.Error("export-jsonl requires split=dev manifest", "manifest", cf.manifestPath, "split", meta.Split)
		return 2
	}
	if err := parquet.ExportJSONLFile(cf.manifestPath, cf.outPath, filter); err != nil {
		logger.Error("export jsonl failed", "out", cf.outPath, "err", err)
		return 1
	}
	return 0
}

func parseExportJSONLFlags(args []string, logger *slog.Logger) (exportJSONLFlags, int) {
	fs := flag.NewFlagSet("export-jsonl", flag.ContinueOnError)
	var cf exportJSONLFlags
	fs.StringVar(&cf.manifestPath, "manifest", "", "path to dev dataset manifest JSON")
	fs.StringVar(&cf.fromDate, "from", "", "optional inclusive start date (YYYY-MM-DD)")
	fs.StringVar(&cf.toDate, "to", "", "optional inclusive end date (YYYY-MM-DD)")
	fs.StringVar(&cf.outPath, "out", "", "output JSONL file path")
	if err := parseFlagsOnly(fs, args); err != nil {
		return exportJSONLFlags{}, flagExitCode(err)
	}
	cf.manifestPath = strings.TrimSpace(cf.manifestPath)
	cf.fromDate = strings.TrimSpace(cf.fromDate)
	cf.toDate = strings.TrimSpace(cf.toDate)
	cf.outPath = strings.TrimSpace(cf.outPath)
	if cf.manifestPath == "" || cf.outPath == "" {
		logger.Error("required flags: --manifest, --out")
		return exportJSONLFlags{}, 2
	}
	return cf, -1
}

func buildExportJSONLFilter(cf exportJSONLFlags, logger *slog.Logger) (forward.RangeFilter, bool) {
	var filter forward.RangeFilter
	var from, to timeline.Date
	if cf.fromDate != "" {
		d, err := timeline.ParseDate(cf.fromDate)
		if err != nil {
			logger.Error("invalid --from", "from", cf.fromDate, "err", err)
			return forward.RangeFilter{}, false
		}
		from = d
		filter.MinAvailUs = d.TimeUTC().UnixMicro()
	}
	if cf.toDate != "" {
		d, err := timeline.ParseDate(cf.toDate)
		if err != nil {
			logger.Error("invalid --to", "to", cf.toDate, "err", err)
			return forward.RangeFilter{}, false
		}
		to = d
		filter.MaxAvailUs = d.AddDays(1).TimeUTC().UnixMicro() - 1
	}
	if !from.IsZero() && !to.IsZero() && to.Before(from) {
		logger.Error("--to precedes --from", "from", cf.fromDate, "to", cf.toDate)
		return forward.RangeFilter{}, false
	}
	return filter, true
}
