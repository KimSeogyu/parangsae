package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/ingest/series"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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
		KISPaper:           kis.CredentialStatus(store, execution.ModePaper),
		KISLive:            kis.CredentialStatus(store, execution.ModeLive),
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
	Market       instrument.Market
	HasDelist    bool
	IsDelisted   bool
	DelistDate   timeline.Date
	CashPerShare fixed.Price
}

type collectOptions struct {
	bgn                  string
	end                  string
	detailTy             string
	symbolsCSV           string
	outDir               string
	useKIS               bool
	useFChart            bool
	fetchDocs            bool
	corpActions          bool
	krxRawDir            string
	seriesCSVPath        string
	marketMapPath        string
	streamOut            string
	reportNameRegex      string
	eventWindow          string
	allowMissingDelisted bool
	allowHoldout         bool
	timeout              time.Duration
	checkCreds           bool
}

func parseCollectFlags(args []string) (collectOptions, error) {
	fs := flag.NewFlagSet("collect", flag.ContinueOnError)
	var opt collectOptions
	fs.StringVar(&opt.bgn, "from", "20150101", "start date YYYYMMDD")
	fs.StringVar(&opt.end, "to", "20241231", "end date YYYYMMDD")
	fs.StringVar(&opt.detailTy, "detail-ty", "D004", "comma-separated OpenDART detail types (e.g. D004,B001)")
	fs.StringVar(&opt.symbolsCSV, "symbols", "", "comma-separated 6-char KRX symbols with optional :KRX_KOSPI/:KRX_KOSDAQ/:KRX_ETF suffix")
	fs.StringVar(&opt.outDir, "out-dir", "./data/kr_events", "output cache directory")
	fs.BoolVar(&opt.useKIS, "kis", false, "collect dual Raw+Adj daily OHLCV via KIS OpenAPI")
	fs.BoolVar(&opt.useFChart, "fchart", false, "collect delisted-inclusive adjusted daily OHLCV via Naver fchart")
	fs.BoolVar(&opt.fetchDocs, "fetch-docs", false, "fetch and cache OpenDART document ZIPs")
	fs.BoolVar(&opt.corpActions, "corp-actions", false, "fetch OpenDART corporate action tables")
	fs.StringVar(&opt.krxRawDir, "krx-raw-dir", "", "directory containing archival KRX daily raw CSV files (<symbol>.csv)")
	fs.StringVar(&opt.seriesCSVPath, "series-csv", "", "optional CSV path of canonical FactSeries records (date,series,symbol,unit,value,available_ts,revision_id)")
	fs.StringVar(&opt.marketMapPath, "market-map", "", "optional JSON path mapping symbol -> KRX_KOSPI/KRX_KOSDAQ")
	fs.StringVar(&opt.streamOut, "stream-out", "", "optional output path for canonical .jsonl fact stream")
	fs.StringVar(&opt.reportNameRegex, "report-name-regex", "", "collect documents and bars only for event filings whose report name matches this RE2 expression")
	fs.StringVar(&opt.eventWindow, "event-window", "", "collect KIS bars only BEFORE:AFTER KRX sessions around each filing, filed corporate action and --market-map delist_date (e.g. 20:60) instead of the full window")
	fs.BoolVar(&opt.allowMissingDelisted, "allow-missing-delisted", false, "write the stream even when event filings lack verified post-filing raw bars; such filings stay in the stream and are logged as bypassed survivorship gaps, as are symbols whose bars end mid-window")
	fs.BoolVar(&opt.allowHoldout, "allow-holdout", false, "explicitly allow collecting dates after 20241231")
	fs.DurationVar(&opt.timeout, "timeout", 30*time.Minute, "collection timeout duration")
	fs.BoolVar(&opt.checkCreds, "check-creds", false, "print safe non-secret credential presence diagnostics and exit")
	if err := parseFlagsOnly(fs, args); err != nil {
		return collectOptions{}, collectExitError{code: flagExitCode(err), err: err}
	}
	return opt, nil
}

func parseCollectKRXMarket(raw string) (instrument.Market, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "KRX_KOSPI", "KOSPI":
		return instrument.MarketKRXKOSPI, nil
	case "KRX_KOSDAQ", "KOSDAQ":
		return instrument.MarketKRXKOSDAQ, nil
	case "KRX_ETF", "ETF":
		return instrument.MarketKRXETF, nil
	default:
		return 0, fmt.Errorf("%w: %q", instrument.ErrInvalidMarket, raw)
	}
}

func parseSymbolToken(tok string) (string, instrument.Market, error) {
	sym := tok
	var mkt instrument.Market
	if symPart, mktPart, hasSuffix := strings.Cut(tok, ":"); hasSuffix {
		sym = strings.TrimSpace(symPart)
		parsedMkt, err := parseCollectKRXMarket(mktPart)
		if err != nil {
			return "", 0, fmt.Errorf("invalid market suffix in --symbols %q: %w", tok, err)
		}
		mkt = parsedMkt
	}
	if err := opendart.ValidateKRXSymbol(sym); err != nil {
		return "", 0, err
	}
	return sym, mkt, nil
}

func parseExplicitSymbolsFlag(raw string) ([]string, map[string]instrument.Market, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil, nil
	}
	var syms []string
	seen := make(map[string]bool)
	mktMap := make(map[string]instrument.Market)
	for _, part := range strings.Split(raw, ",") {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		sym, mkt, err := parseSymbolToken(tok)
		if err != nil {
			return nil, nil, err
		}
		if prevMkt, ok := mktMap[sym]; ok && mkt != 0 && prevMkt != mkt {
			return nil, nil, fmt.Errorf("conflicting market overrides for symbol %s", sym)
		}
		if mkt != 0 {
			mktMap[sym] = mkt
		}
		if !seen[sym] {
			seen[sym] = true
			syms = append(syms, sym)
		}
	}
	if len(syms) == 0 {
		return nil, nil, fmt.Errorf("--symbols contains no valid KRX symbols")
	}
	return syms, mktMap, nil
}

func decodeMarketMapEntry(sym string, val json.RawMessage) (marketMapEntry, error) {
	trimmed := bytes.TrimSpace(val)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var mktStr string
		if err := json.Unmarshal(trimmed, &mktStr); err != nil {
			return marketMapEntry{}, err
		}
		mkt, err := parseCollectKRXMarket(mktStr)
		if err != nil {
			return marketMapEntry{}, fmt.Errorf("market-map %s: %w", sym, err)
		}
		return marketMapEntry{Market: mkt}, nil
	}
	var obj struct {
		Market       string        `json:"market"`
		IsDelisted   bool          `json:"is_delisted"`
		DelistDate   timeline.Date `json:"delist_date"`
		CashPerShare fixed.Price   `json:"cash_per_share"`
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&obj); err != nil {
		return marketMapEntry{}, fmt.Errorf("market-map %s: %w", sym, err)
	}
	var mkt instrument.Market
	if strings.TrimSpace(obj.Market) != "" {
		parsedMkt, err := parseCollectKRXMarket(obj.Market)
		if err != nil {
			return marketMapEntry{}, fmt.Errorf("market-map %s: %w", sym, err)
		}
		mkt = parsedMkt
	}
	isDelist := obj.IsDelisted || !obj.DelistDate.IsZero()
	return marketMapEntry{
		Market: mkt, HasDelist: isDelist, IsDelisted: isDelist,
		DelistDate: obj.DelistDate, CashPerShare: obj.CashPerShare,
	}, nil
}

func loadMarketMapFile(path string) (map[string]marketMapEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rawEntries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawEntries); err != nil {
		return nil, err
	}
	out := make(map[string]marketMapEntry, len(rawEntries))
	for symKey, val := range rawEntries {
		sym := strings.TrimSpace(symKey)
		if err := opendart.ValidateKRXSymbol(sym); err != nil {
			return nil, err
		}
		entry, err := decodeMarketMapEntry(sym, val)
		if err != nil {
			return nil, err
		}
		out[sym] = entry
	}
	return out, nil
}

func parseDetailTypes(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, p := range strings.Split(raw, ",") {
		dt := strings.TrimSpace(p)
		if dt == "" || seen[dt] {
			continue
		}
		seen[dt] = true
		out = append(out, dt)
	}
	return out
}

func matchEventDisclosureFamily(reportName string) (event.Family, bool) {
	for _, p := range streamDisclosureParsers {
		if p.Matches(reportName) {
			return p.Family(), true
		}
	}
	return "", false
}

func parseFilingDate(item opendart.ListItem) (timeline.Date, error) {
	if s := strings.TrimSpace(item.RceptDt); s != "" {
		if dt, err := timeline.ParseDate(s); err == nil {
			return dt, nil
		}
	}
	return filingSubmissionDate(item)
}

func filingSubmissionDate(item opendart.ListItem) (timeline.Date, error) {
	if err := opendart.ValidateRceptNo(item.RceptNo); err != nil {
		return timeline.Date{}, err
	}
	return timeline.ParseDate(item.RceptNo[:8])
}

func loadCollectSeriesCSV(opt collectOptions, holdoutCutoff timeline.Date, logger *slog.Logger) ([]pit.SeriesRecord, error) {
	if strings.TrimSpace(opt.seriesCSVPath) == "" {
		return nil, nil
	}
	if strings.TrimSpace(opt.streamOut) == "" {
		err := fmt.Errorf("--series-csv requires --stream-out")
		logger.Error("invalid --series-csv usage", "err", err)
		return nil, collectExitError{code: 2, err: err}
	}
	imported, err := series.LoadCSVFile(opt.seriesCSVPath)
	if err != nil {
		logger.Error("load --series-csv failed", "path", opt.seriesCSVPath, "err", err)
		return nil, collectExitError{code: 2, err: err}
	}
	if opt.allowHoldout {
		return imported, nil
	}
	for _, sr := range imported {
		avDate := timeline.DateFromKSTMicros(sr.AvailableTs.Micros())
		if sr.Date.After(holdoutCutoff) || avDate.After(holdoutCutoff) {
			err := fmt.Errorf("refusing holdout series row without --allow-holdout: %s date=%s available=%s", sr.Series, sr.Date.ISO(), avDate.ISO())
			logger.Error("holdout series rejected", "err", err)
			return nil, collectExitError{code: 2, err: err}
		}
	}
	return imported, nil
}
