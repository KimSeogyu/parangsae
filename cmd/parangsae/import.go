package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/timeline"
)

type importFlags struct {
	format       string
	inputPath    string
	outputPath   string
	symbol       string
	marketName   string
	fromRaw      string
	toRaw        string
	yahooBaseURL string
}

func parseImportFlags(args []string) (importFlags, error) {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	var f importFlags
	fs.StringVar(&f.format, "format", "", "input format: csv | yahoo-csv | yahoo-fetch | binance-kline | binance-funding")
	fs.StringVar(&f.inputPath, "input", "", "input file path (required for file formats)")
	fs.StringVar(&f.outputPath, "output", "", "output canonical JSONL stream path")
	fs.StringVar(&f.symbol, "symbol", "", "instrument symbol")
	fs.StringVar(&f.marketName, "market", "US", "market rules: KRX_ETF | KRX_KOSPI | KRX_KOSDAQ | US | CRYPTO_SPOT | CRYPTO_PERP")
	fs.StringVar(&f.fromRaw, "from", "", "optional inclusive start date for yahoo-fetch (YYYY-MM-DD)")
	fs.StringVar(&f.toRaw, "to", "", "optional inclusive end date for yahoo-fetch (YYYY-MM-DD)")
	fs.StringVar(&f.yahooBaseURL, "yahoo-base-url", "", "optional Yahoo Finance base URL override")
	if err := parseFlagsOnly(fs, args); err != nil {
		return importFlags{}, err
	}
	return f, nil
}

func validateImportFlags(f importFlags, logger *slog.Logger) (instrument.Market, bool) {
	format := strings.TrimSpace(f.format)
	switch format {
	case "csv", "yahoo-csv", "yahoo-fetch", "binance-kline", "binance-funding":
	default:
		logger.Error("invalid or missing --format", "format", f.format)
		return 0, false
	}
	if strings.TrimSpace(f.outputPath) == "" || strings.TrimSpace(f.symbol) == "" {
		logger.Error("required flags: --output, --symbol")
		return 0, false
	}
	if format != "yahoo-fetch" && strings.TrimSpace(f.inputPath) == "" {
		logger.Error("--input is required for format", "format", format)
		return 0, false
	}
	mkt, err := ParseMarket(f.marketName)
	if err != nil {
		logger.Error("invalid --market", "market", f.marketName, "err", err)
		return 0, false
	}
	if err := court.VerifyOutputPaths(court.TrialLog{}, []court.FlagPath{{Flag: "--output", Path: f.outputPath}}, []court.FlagPath{{Flag: "--input", Path: f.inputPath}}); err != nil {
		logger.Error("output path refused; nothing was imported", "err", err)
		return 0, false
	}
	return mkt, true
}

func parseOptionalImportDate(raw string) (timeline.Date, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return timeline.Date{}, nil
	}
	return timeline.ParseDate(s)
}

func executeImport(f importFlags, mkt instrument.Market) (*timeline.Stream, error) {
	sym := strings.TrimSpace(f.symbol)
	switch strings.TrimSpace(f.format) {
	case "csv":
		return data.ImportOHLCVCSV(f.inputPath, f.outputPath, sym, mkt)
	case "yahoo-csv":
		return data.ImportYahooCSV(f.inputPath, f.outputPath, sym, mkt)
	case "binance-kline":
		return data.ImportBinanceVisionCSV(data.BinanceImportConfig{
			InputPath: f.inputPath, OutputPath: f.outputPath, Symbol: sym, Market: mkt, Kind: data.BinanceKlines,
		})
	case "binance-funding":
		return data.ImportBinanceVisionCSV(data.BinanceImportConfig{
			InputPath: f.inputPath, OutputPath: f.outputPath, Symbol: sym, Market: mkt, Kind: data.BinanceFunding,
		})
	case "yahoo-fetch":
		return executeYahooFetchImport(f, sym, mkt)
	default:
		return nil, fmt.Errorf("unsupported format %q", f.format)
	}
}

func executeYahooFetchImport(f importFlags, sym string, mkt instrument.Market) (*timeline.Stream, error) {
	fromDate, err := parseOptionalImportDate(f.fromRaw)
	if err != nil {
		return nil, fmt.Errorf("invalid --from date: %w", err)
	}
	toDate, err := parseOptionalImportDate(f.toRaw)
	if err != nil {
		return nil, fmt.Errorf("invalid --to date: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return data.ImportYahooDaily(ctx, data.YahooFetchConfig{
		Symbol:  sym,
		Market:  mkt,
		From:    fromDate,
		To:      toDate,
		BaseURL: strings.TrimSpace(f.yahooBaseURL),
	}, f.outputPath)
}

func runImport(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	f, err := parseImportFlags(args)
	if err != nil {
		return flagExitCode(err)
	}
	mkt, ok := validateImportFlags(f, logger)
	if !ok {
		return 2
	}
	stream, err := executeImport(f, mkt)
	if err != nil {
		logger.Error("import failed", "err", err)
		return 1
	}
	summary := struct {
		Status string `json:"status"`
		Format string `json:"format"`
		Symbol string `json:"symbol"`
		Facts  int    `json:"facts"`
		Output string `json:"output"`
	}{
		Status: "ok",
		Format: strings.TrimSpace(f.format),
		Symbol: strings.TrimSpace(f.symbol),
		Facts:  stream.Len(),
		Output: f.outputPath,
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(summary); err != nil {
		logger.Error("encode import summary failed", "err", err)
		return 1
	}
	return 0
}
