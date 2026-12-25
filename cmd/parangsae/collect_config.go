package main

import (
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

type credReport struct {
	SearchedFiles      []string              `json:"searched_files"`
	LoadedFiles        []string              `json:"loaded_files"`
	PermissionWarnings []string              `json:"permission_warnings,omitempty"`
	OpenDART           []secrets.FieldStatus `json:"opendart"`
	KISPaper           []secrets.FieldStatus `json:"kis_paper"`
	KISLive            []secrets.FieldStatus `json:"kis_live"`
}

func buildCredReport(store *secrets.Store) credReport {
	return credReport{
		SearchedFiles:      store.SearchedPaths(),
		LoadedFiles:        store.LoadedPaths(),
		PermissionWarnings: store.PermissionWarnings(),
		OpenDART:           opendart.CredentialStatus(store),
		KISPaper:           kis.CredentialStatus(store, spec.EnvPaper),
		KISLive:            kis.CredentialStatus(store, spec.EnvLive),
	}
}

type collectExitError struct {
	code int
	err  error
}

func (e collectExitError) Error() string { return e.err.Error() }
func (e collectExitError) Unwrap() error { return e.err }

type collectEnv struct {
	store             *secrets.Store
	dartBaseURL       string
	kisBaseURL        string
	fchartBaseURL     string
	kisTokenCachePath string
	now               func() time.Time
}

type marketMapEntry struct {
	Board        spec.Board
	HasDelist    bool
	IsDelisted   bool
	DelistDate   timeline.Date
	CashPerShare fixed.Int128
}

type collectOptions struct {
	venue                string
	marketType           string
	assetClass           string
	interval             string
	split                string
	holdoutStart         string
	holdoutEnd           string
	specDir              string
	specDirSet           bool
	cacheDir             string
	outDir               string
	manifestOut          string
	bgn                  string
	end                  string
	fromSet              bool
	toSet                bool
	detailTy             string
	symbolsCSV           string
	useKIS               bool
	useFChart            bool
	fetchDocs            bool
	corpActions          bool
	krxRawDir            string
	seriesCSVPath        string
	marketMapPath        string
	reportNameRegex      string
	eventWindow          string
	allowMissingDelisted bool
	timeout              time.Duration
	checkCreds           bool
}

func parseCollectFlags(args []string) (collectOptions, error) {
	fs := flag.NewFlagSet("collect", flag.ContinueOnError)
	var opt collectOptions
	fs.StringVar(&opt.venue, "venue", "KRX", "venue ID (KRX only; use parangsae import for other venues)")
	fs.StringVar(&opt.marketType, "market-type", "", "optional KRX market type: equity | etf")
	fs.StringVar(&opt.assetClass, "asset-class", string(spec.AssetKRXEquity), "dataset asset class (KRX_EQUITY)")
	fs.StringVar(&opt.interval, "interval", "1d", "bar interval (1d only; use parangsae import for other intervals)")
	fs.StringVar(&opt.split, "split", "dev", "dataset split: dev | holdout")
	fs.StringVar(&opt.holdoutStart, "holdout-start", "", "inclusive holdout start date YYYY-MM-DD (required for --split=holdout)")
	fs.StringVar(&opt.holdoutEnd, "holdout-end", "", "inclusive holdout end date YYYY-MM-DD (required for --split=holdout)")
	fs.StringVar(&opt.specDir, "spec-dir", "spec/markets", "market specification directory")
	fs.StringVar(&opt.cacheDir, "cache-dir", "./.parangsae_data/kr_events", "output cache directory")
	fs.StringVar(&opt.outDir, "out-dir", "", "optional Parquet dataset output directory")
	fs.StringVar(&opt.manifestOut, "manifest-out", "", "optional Parquet manifest path (defaults to <out-dir>/manifest.json)")
	fs.StringVar(&opt.bgn, "from", "20150101", "start date YYYYMMDD or YYYY-MM-DD")
	fs.StringVar(&opt.end, "to", "20241231", "end date YYYYMMDD or YYYY-MM-DD")
	fs.StringVar(&opt.detailTy, "detail-ty", "D004", "comma-separated OpenDART detail types (e.g. D004,B001)")
	fs.StringVar(&opt.symbolsCSV, "symbols", "", "comma-separated KRX symbols with optional :KOSPI/:KOSDAQ/:ETF suffix")
	fs.BoolVar(&opt.useKIS, "kis", false, "collect dual Raw+Adj daily OHLCV via KIS OpenAPI")
	fs.BoolVar(&opt.useFChart, "fchart", false, "collect delisted-inclusive adjusted daily OHLCV via Naver fchart")
	fs.BoolVar(&opt.fetchDocs, "fetch-docs", false, "fetch and cache OpenDART document ZIPs")
	fs.BoolVar(&opt.corpActions, "corp-actions", false, "fetch OpenDART corporate action tables")
	fs.StringVar(&opt.krxRawDir, "krx-raw-dir", "", "directory containing archival KRX daily raw CSV files (<symbol>.csv)")
	fs.StringVar(&opt.seriesCSVPath, "series-csv", "", "optional CSV path of canonical FactSeries records")
	fs.StringVar(&opt.marketMapPath, "market-map", "", "optional JSON path mapping symbol -> KOSPI/KOSDAQ/ETF")
	fs.StringVar(&opt.reportNameRegex, "report-name-regex", "", "collect documents and bars only for matching report names")
	fs.StringVar(&opt.eventWindow, "event-window", "", "collect KIS bars only BEFORE:AFTER KRX sessions around events")
	fs.BoolVar(&opt.allowMissingDelisted, "allow-missing-delisted", false, "write dataset even when event filings lack post-filing raw bars")
	fs.DurationVar(&opt.timeout, "timeout", 30*time.Minute, "collection timeout duration")
	fs.BoolVar(&opt.checkCreds, "check-creds", false, "print safe non-secret credential presence diagnostics and exit")
	if err := parseFlagsOnly(fs, args); err != nil {
		return collectOptions{}, collectExitError{code: flagExitCode(err), err: err}
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "from":
			opt.fromSet = true
		case "to":
			opt.toSet = true
		case "spec-dir":
			opt.specDirSet = true
		}
	})
	return opt, nil
}

func parseCollectKRXBoard(raw string) (spec.Board, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "KRX_KOSPI", "KOSPI":
		return spec.BoardKOSPI, nil
	case "KRX_KOSDAQ", "KOSDAQ":
		return spec.BoardKOSDAQ, nil
	case "KRX_ETF", "ETF":
		return spec.BoardETF, nil
	default:
		return "", fmt.Errorf("%w: %q", spec.ErrInvalidID, raw)
	}
}

func boardMarketType(board spec.Board) spec.MarketType {
	if board == spec.BoardETF {
		return spec.MarketETF
	}
	return spec.MarketEquity
}

func parseFourPartSymbolToken(tok string, parts []string) (string, spec.Board, error) {
	if strings.TrimSpace(parts[0]) != string(spec.VenueIDKRX) {
		return "", "", fmt.Errorf("invalid venue in --symbols %q: KRX expected", tok)
	}
	mt := spec.MarketType(strings.TrimSpace(parts[1]))
	if mt != spec.MarketEquity && mt != spec.MarketETF {
		return "", "", fmt.Errorf("invalid market_type in --symbols %q", tok)
	}
	sym := strings.TrimSpace(parts[2])
	board, err := parseCollectKRXBoard(parts[3])
	if err != nil || boardMarketType(board) != mt {
		return "", "", fmt.Errorf("invalid market_type/board in --symbols %q", tok)
	}
	return sym, board, nil
}

func parseSymbolToken(tok string, flagMkt spec.MarketType) (string, spec.Board, error) {
	parts := strings.Split(tok, ":")
	var sym string
	var board spec.Board
	var err error
	switch len(parts) {
	case 1:
		sym = strings.TrimSpace(parts[0])
	case 2:
		sym = strings.TrimSpace(parts[0])
		if board, err = parseCollectKRXBoard(parts[1]); err != nil {
			return "", "", fmt.Errorf("invalid board suffix in --symbols %q: %w", tok, err)
		}
	case 4:
		if sym, board, err = parseFourPartSymbolToken(tok, parts); err != nil {
			return "", "", err
		}
	default:
		return "", "", fmt.Errorf("invalid --symbols token %q", tok)
	}
	if err := opendart.ValidateKRXSymbol(sym); err != nil {
		return "", "", err
	}
	if flagMkt != "" && board != "" && boardMarketType(board) != flagMkt {
		return "", "", fmt.Errorf("symbol %s board %s conflicts with --market-type=%s", sym, board, flagMkt)
	}
	if board == "" && flagMkt == spec.MarketETF {
		board = spec.BoardETF
	}
	return sym, board, nil
}

func parseExplicitSymbolsFlag(raw string, flagMkt spec.MarketType) ([]string, map[string]spec.Board, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil, nil
	}
	var syms []string
	seen := make(map[string]bool)
	boardMap := make(map[string]spec.Board)
	for _, part := range strings.Split(raw, ",") {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		sym, board, err := parseSymbolToken(tok, flagMkt)
		if err != nil {
			return nil, nil, err
		}
		if prev, ok := boardMap[sym]; ok && board != "" && prev != board {
			return nil, nil, fmt.Errorf("conflicting market overrides for symbol %s", sym)
		}
		if board != "" {
			boardMap[sym] = board
		}
		if !seen[sym] {
			seen[sym] = true
			syms = append(syms, sym)
		}
	}
	if len(syms) == 0 {
		return nil, nil, fmt.Errorf("--symbols contains no valid KRX symbols")
	}
	return syms, boardMap, nil
}
