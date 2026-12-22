package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"parangsae/internal/broker/kis"
	"parangsae/internal/event"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/ingest/fchart"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/ingest/series"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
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
}

type marketMapEntry struct {
	Market       instrument.Market
	HasDelist    bool
	IsDelisted   bool
	DelistDate   timeline.Date
	CashPerShare fixed.Price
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
		sym := tok
		var mkt instrument.Market
		if symPart, mktPart, hasSuffix := strings.Cut(tok, ":"); hasSuffix {
			sym = strings.TrimSpace(symPart)
			parsedMkt, err := parseCollectKRXMarket(mktPart)
			if err != nil {
				return nil, nil, fmt.Errorf("invalid market suffix in --symbols %q: %w", tok, err)
			}
			mkt = parsedMkt
		}
		if err := opendart.ValidateKRXSymbol(sym); err != nil {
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
		trimmed := bytes.TrimSpace(val)
		if len(trimmed) > 0 && trimmed[0] == '"' {
			var mktStr string
			if err := json.Unmarshal(trimmed, &mktStr); err != nil {
				return nil, err
			}
			mkt, err := parseCollectKRXMarket(mktStr)
			if err != nil {
				return nil, fmt.Errorf("market-map %s: %w", sym, err)
			}
			out[sym] = marketMapEntry{Market: mkt}
			continue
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
			return nil, fmt.Errorf("market-map %s: %w", sym, err)
		}
		var mkt instrument.Market
		if strings.TrimSpace(obj.Market) != "" {
			parsedMkt, err := parseCollectKRXMarket(obj.Market)
			if err != nil {
				return nil, fmt.Errorf("market-map %s: %w", sym, err)
			}
			mkt = parsedMkt
		}
		isDelist := obj.IsDelisted || !obj.DelistDate.IsZero()
		out[sym] = marketMapEntry{
			Market:       mkt,
			HasDelist:    isDelist,
			IsDelisted:   isDelist,
			DelistDate:   obj.DelistDate,
			CashPerShare: obj.CashPerShare,
		}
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
	if err := opendart.ValidateRceptNo(item.RceptNo); err != nil {
		return timeline.Date{}, err
	}
	return timeline.ParseDate(item.RceptNo[:8])
}

func readCachedKISDualBarsIfPresent(path string) ([]kis.DualDailyBar, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var bars []kis.DualDailyBar
	if err := json.Unmarshal(raw, &bars); err != nil {
		return nil, err
	}
	return bars, nil
}

func readCachedBarsIfPresent(path string) ([]pit.MarketBar, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var bars []pit.MarketBar
	if err := json.Unmarshal(raw, &bars); err != nil {
		return nil, err
	}
	return bars, nil
}

func lastActiveKISDualBarDate(bars []kis.DualDailyBar) timeline.Date {
	var last timeline.Date
	for _, db := range bars {
		b := db.Bar
		if !b.IsDelisted && !b.IsHalted && b.Date.After(last) {
			last = b.Date
		}
	}
	return last
}

func lastActiveBarDate(bars []pit.MarketBar) timeline.Date {
	var last timeline.Date
	for _, b := range bars {
		if !b.IsDelisted && !b.IsHalted && b.Date.After(last) {
			last = b.Date
		}
	}
	return last
}

func hasAnyBarAfterDate(kisBars []kis.DualDailyBar, krxBars, fcBars []pit.MarketBar, after timeline.Date) bool {
	switch {
	case len(kisBars) > 0:
		for _, db := range kisBars {
			if db.Bar.Date.After(after) {
				return true
			}
		}
	case len(krxBars) > 0:
		for _, b := range krxBars {
			if b.Date.After(after) {
				return true
			}
		}
	case len(fcBars) > 0:
		for _, b := range fcBars {
			if b.Date.After(after) {
				return true
			}
		}
	}
	return false
}

func isFilingCoveredByVerifiedBars(bars []pit.MarketBar, delistAvailUs timeline.UtcMicros, filingDate timeline.Date, filingAvail timeline.AvailableTs) bool {
	hasAnyVerified := false
	for _, b := range bars {
		if b.VerifiedRaw && !b.IsDelisted && !b.IsHalted {
			hasAnyVerified = true
			break
		}
	}
	if !hasAnyVerified {
		return false
	}
	availUs := filingAvail.Micros()
	if availUs <= 0 {
		availUs = filingDate.KSTMarketOpenMicros() + eod1800OffsetMicros
	}
	needNextDay := availUs >= filingDate.KSTMarketCloseMicros()
	for _, b := range bars {
		if !b.VerifiedRaw || b.IsDelisted || b.IsHalted {
			continue
		}
		if b.Date.KSTMarketCloseMicros() > availUs && (!needNextDay || b.Date.After(filingDate)) {
			return true
		}
	}
	return delistAvailUs > availUs
}

func runCollect(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	err := runCollectWithEnv(args, collectEnv{store: secrets.Load()}, logger)
	if err == nil {
		return 0
	}
	var exitErr collectExitError
	if errors.As(err, &exitErr) {
		return exitErr.code
	}
	return 1
}

func runCollectWithEnv(args []string, env collectEnv, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(os.Stderr, nil))
	}
	store := env.store
	if store == nil {
		store = secrets.Load()
	}

	fs := flag.NewFlagSet("collect", flag.ContinueOnError)
	bgn := fs.String("from", "20150101", "start date YYYYMMDD")
	end := fs.String("to", "20241231", "end date YYYYMMDD")
	detailTy := fs.String("detail-ty", "D004", "comma-separated OpenDART detail types (e.g. D004,B001)")
	symbolsCSV := fs.String("symbols", "", "comma-separated 6-char KRX symbols with optional :KRX_KOSPI/:KRX_KOSDAQ/:KRX_ETF suffix")
	outDir := fs.String("out-dir", "./data/kr_events", "output cache directory")
	useKIS := fs.Bool("kis", false, "collect dual Raw+Adj daily OHLCV via KIS OpenAPI")
	useFChart := fs.Bool("fchart", false, "collect delisted-inclusive adjusted daily OHLCV via Naver fchart")
	fetchDocs := fs.Bool("fetch-docs", false, "fetch and cache OpenDART document ZIPs")
	corpActions := fs.Bool("corp-actions", false, "fetch OpenDART corporate action tables")
	krxRawDir := fs.String("krx-raw-dir", "", "directory containing archival KRX daily raw CSV files (<symbol>.csv)")
	seriesCSVPath := fs.String("series-csv", "", "optional CSV path of canonical FactSeries records (date,series,symbol,unit,value,available_ts,revision_id)")
	marketMapPath := fs.String("market-map", "", "optional JSON path mapping symbol -> KRX_KOSPI/KRX_KOSDAQ")
	streamOut := fs.String("stream-out", "", "optional output path for canonical .jsonl fact stream")
	allowMissingDelisted := fs.Bool("allow-missing-delisted", false, "allow writing stream when an event symbol lacks verified raw bars")
	allowHoldout := fs.Bool("allow-holdout", false, "explicitly allow collecting dates after 20241231")
	timeout := fs.Duration("timeout", 30*time.Minute, "collection timeout duration")
	checkCreds := fs.Bool("check-creds", false, "print safe non-secret credential presence diagnostics and exit")
	if err := fs.Parse(args); err != nil {
		return collectExitError{code: 2, err: err}
	}

	if *checkCreds {
		report := buildCredReport(store)
		raw, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			logger.Error("marshal credential diagnostics failed", "err", err)
			return collectExitError{code: 1, err: err}
		}
		fmt.Println(string(raw))
		return nil
	}

	if *timeout <= 0 {
		err := fmt.Errorf("invalid --timeout %s: must be > 0", *timeout)
		logger.Error("invalid --timeout", "err", err)
		return collectExitError{code: 2, err: err}
	}
	endDate, err := timeline.ParseDate(*end)
	if err != nil {
		logger.Error("invalid --to date", "err", err)
		return collectExitError{code: 2, err: err}
	}
	holdoutCutoff := timeline.MakeDate(2024, time.December, 31)
	if !*allowHoldout && endDate.After(holdoutCutoff) {
		err := fmt.Errorf("refusing holdout collection without --allow-holdout: to=%s", *end)
		logger.Error("refusing holdout collection without --allow-holdout", "to", *end)
		return collectExitError{code: 2, err: err}
	}
	bgnDate, err := timeline.ParseDate(*bgn)
	if err != nil {
		logger.Error("invalid --from date", "err", err)
		return collectExitError{code: 2, err: err}
	}
	if bgnDate.After(endDate) {
		err := fmt.Errorf("--from %s is after --to %s", bgnDate.ISO(), endDate.ISO())
		logger.Error("invalid date range", "err", err)
		return collectExitError{code: 2, err: err}
	}

	if strings.TrimSpace(*seriesCSVPath) != "" && strings.TrimSpace(*streamOut) == "" {
		err := fmt.Errorf("--series-csv requires --stream-out")
		logger.Error("invalid --series-csv usage", "err", err)
		return collectExitError{code: 2, err: err}
	}
	var importedSeries []pit.SeriesRecord
	if strings.TrimSpace(*seriesCSVPath) != "" {
		importedSeries, err = series.LoadCSVFile(*seriesCSVPath)
		if err != nil {
			logger.Error("load --series-csv failed", "path", *seriesCSVPath, "err", err)
			return collectExitError{code: 2, err: err}
		}
		if !*allowHoldout {
			for _, sr := range importedSeries {
				avDate := timeline.DateFromKSTMicros(sr.AvailableTs.Micros())
				if sr.Date.After(holdoutCutoff) || avDate.After(holdoutCutoff) {
					err := fmt.Errorf("refusing holdout series row without --allow-holdout: %s date=%s available=%s", sr.Series, sr.Date.ISO(), avDate.ISO())
					logger.Error("holdout series rejected", "err", err)
					return collectExitError{code: 2, err: err}
				}
			}
		}
	}
	explicitSyms, explicitMkts, err := parseExplicitSymbolsFlag(*symbolsCSV)
	if err != nil {
		logger.Error("invalid --symbols", "err", err)
		return collectExitError{code: 2, err: err}
	}
	explicitSymSet := make(map[string]bool, len(explicitSyms))
	for _, s := range explicitSyms {
		explicitSymSet[s] = true
	}

	var fileMarketMap map[string]marketMapEntry
	if strings.TrimSpace(*marketMapPath) != "" {
		fileMarketMap, err = loadMarketMapFile(*marketMapPath)
		if err != nil {
			logger.Error("load --market-map failed", "err", err)
			return collectExitError{code: 1, err: err}
		}
	}

	detailTypes := parseDetailTypes(*detailTy)
	wantStream := strings.TrimSpace(*streamOut) != ""
	wantDocs := *fetchDocs || wantStream
	wantCorpActions := *corpActions || wantStream

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	dartBaseURL := env.dartBaseURL
	if dartBaseURL == "" {
		dartBaseURL, _, _, _ = store.Lookup("OPENDART_BASE_URL")
	}
	fchartBaseURL := env.fchartBaseURL
	if fchartBaseURL == "" {
		fchartBaseURL, _, _, _ = store.Lookup("FCHART_BASE_URL")
	}

	var dartClient *opendart.Client
	getDARTClient := func() (*opendart.Client, error) {
		if dartClient != nil {
			return dartClient, nil
		}
		key, err := opendart.LoadKeyFromStore(store)
		if err != nil {
			return nil, err
		}
		dartClient = opendart.New(key, dartBaseURL)
		return dartClient, nil
	}

	var kisClient *kis.Client
	kisInitAttempted := false
	getKISClient := func() (*kis.Client, error) {
		if kisClient != nil {
			return kisClient, nil
		}
		if kisInitAttempted {
			return nil, kis.ErrMissingCreds
		}
		kisInitAttempted = true
		cfg, err := kis.LoadConfigFromStore(store, execution.ModePaper)
		if err != nil {
			return nil, err
		}
		if env.kisBaseURL != "" {
			cfg.BaseURL = env.kisBaseURL
		}
		if env.kisTokenCachePath != "" {
			cfg.TokenCachePath = env.kisTokenCachePath
		}
		c, err := kis.NewClient(cfg)
		if err != nil {
			return nil, err
		}
		kisClient = c
		return kisClient, nil
	}

	if *useKIS {
		if _, err := getKISClient(); err != nil {
			logger.Error("init kis client failed", "err", err)
			return collectExitError{code: 1, err: err}
		}
	}

	var allDARTItems []opendart.ListItem
	seenRcept := make(map[string]bool)
	if len(detailTypes) > 0 {
		dc, err := getDARTClient()
		if err != nil {
			logger.Error("load opendart key failed", "err", err)
			return collectExitError{code: 1, err: err}
		}
		for _, dtTy := range detailTypes {
			items, err := dc.FetchListRange(ctx, bgnDate, endDate, dtTy)
			if err != nil {
				logger.Error("opendart list fetch failed", "detail_ty", dtTy, "err", err)
				return collectExitError{code: 1, err: err}
			}
			filtered := items
			if len(explicitSyms) > 0 {
				filtered = make([]opendart.ListItem, 0, len(items))
				for _, it := range items {
					if explicitSymSet[strings.TrimSpace(it.StockCode)] {
						filtered = append(filtered, it)
					}
				}
			}
			raw, err := json.MarshalIndent(filtered, "", "  ")
			if err != nil {
				logger.Error("marshal dart list failed", "err", err)
				return collectExitError{code: 1, err: err}
			}
			outPath := filepath.Join(*outDir, fmt.Sprintf("dart_%s_%s_%s.json", strings.ToLower(dtTy), bgnDate.Compact(), endDate.Compact()))
			if err := forward.WriteFileAtomic(outPath, raw, 0o600); err != nil {
				logger.Error("write dart list failed", "err", err)
				return collectExitError{code: 1, err: err}
			}
			logger.Info("opendart list collected", "detail_ty", dtTy, "count", len(filtered), "path", outPath)

			for _, it := range filtered {
				rceptNo := strings.TrimSpace(it.RceptNo)
				if rceptNo != "" {
					if seenRcept[rceptNo] {
						continue
					}
					seenRcept[rceptNo] = true
				}
				allDARTItems = append(allDARTItems, it)
			}
		}
	}

	var matchedFilings []opendart.ListItem
	filingMktBySym := make(map[string]instrument.Market)
	corpCodeBySym := make(map[string]string)
	corpNameBySym := make(map[string]string)

	for _, it := range allDARTItems {
		sym := strings.TrimSpace(it.StockCode)
		if sym == "" || opendart.ValidateKRXSymbol(sym) != nil {
			continue
		}
		if strings.TrimSpace(it.CorpCls) == "N" || strings.Contains(it.Rm, "넥") {
			continue
		}
		if len(explicitSyms) > 0 && !explicitSymSet[sym] {
			continue
		}
		it.StockCode = sym
		it.RceptNo = strings.TrimSpace(it.RceptNo)
		it.CorpCode = strings.TrimSpace(it.CorpCode)
		it.CorpName = strings.TrimSpace(it.CorpName)
		if mkt, ok := opendart.ResolveMarketFromFiling(it.CorpCls, it.Rm); ok {
			filingMktBySym[sym] = mkt
		}
		if opendart.ValidateCorpCode(it.CorpCode) == nil {
			corpCodeBySym[sym] = it.CorpCode
		}
		if it.CorpName != "" {
			corpNameBySym[sym] = it.CorpName
		}
		if _, matched := matchEventDisclosureFamily(it.ReportNm); matched {
			matchedFilings = append(matchedFilings, it)
		}
	}

	var targetSyms []string
	if len(explicitSyms) > 0 {
		targetSyms = append(targetSyms, explicitSyms...)
	} else {
		seenSym := make(map[string]bool)
		for _, it := range matchedFilings {
			if !seenSym[it.StockCode] {
				seenSym[it.StockCode] = true
				targetSyms = append(targetSyms, it.StockCode)
			}
		}
		sort.Strings(targetSyms)
	}

	needSymbolWork := *useKIS || *useFChart || strings.TrimSpace(*krxRawDir) != "" || wantCorpActions || wantStream
	resolvedMarket := make(map[string]instrument.Market, len(targetSyms))
	kisMetaBySym := make(map[string]kis.SymbolMeta)

	if needSymbolWork && len(targetSyms) > 0 {
		for _, sym := range targetSyms {
			var mkt instrument.Market
			if m, ok := explicitMkts[sym]; ok && m != 0 {
				mkt = m
			} else if entry, ok := fileMarketMap[sym]; ok && entry.Market != 0 {
				mkt = entry.Market
			} else if m, ok := filingMktBySym[sym]; ok && m != 0 {
				mkt = m
			} else {
				kc, err := getKISClient()
				if err != nil {
					err = fmt.Errorf("unresolved market for symbol %s (no --symbols suffix, --market-map, OpenDART corp_cls, or KIS credentials): %w", sym, err)
					logger.Error("resolve symbol market failed", "symbol", sym, "err", err)
					return collectExitError{code: 1, err: err}
				}
				meta, err := kc.FetchSymbolMeta(ctx, sym)
				if err != nil {
					err = fmt.Errorf("unresolved market for symbol %s: %w", sym, err)
					logger.Error("resolve symbol market via kis failed", "symbol", sym, "err", err)
					return collectExitError{code: 1, err: err}
				}
				kisMetaBySym[sym] = meta
				mkt = meta.Market
			}
			if !instrument.IsKRXExchangeMarket(mkt) {
				err := fmt.Errorf("unresolved KRX market for symbol %s", sym)
				logger.Error("unresolved KRX market", "symbol", sym)
				return collectExitError{code: 1, err: err}
			}
			resolvedMarket[sym] = mkt
		}
	}

	var linkedDisclosures []opendart.RawDisclosure
	if wantDocs && len(matchedFilings) > 0 {
		dc, err := getDARTClient()
		if err != nil {
			logger.Error("load opendart key for docs failed", "err", err)
			return collectExitError{code: 1, err: err}
		}
		docDir := filepath.Join(*outDir, "dart_docs")
		rawDisclosures := make([]opendart.RawDisclosure, 0, len(matchedFilings))
		for _, it := range matchedFilings {
			zipPath, err := dc.FetchDocumentZipCached(ctx, it.RceptNo, docDir)
			if err != nil {
				if errors.Is(err, opendart.ErrDocumentNotFound) {
					logger.Info("skipping opendart filing without xml document", "rcept_no", it.RceptNo, "report_nm", it.ReportNm)
					continue
				}
				logger.Error("fetch opendart document zip failed", "rcept_no", it.RceptNo, "err", err)
				return collectExitError{code: 1, err: err}
			}
			plainText, err := opendart.ReadZipPlainText(zipPath)
			if err != nil {
				logger.Error("read opendart document zip failed", "rcept_no", it.RceptNo, "err", err)
				return collectExitError{code: 1, err: err}
			}
			rawDisclosures = append(rawDisclosures, opendart.RawDisclosure{
				Item:      it,
				PlainText: plainText,
			})
		}
		linkedDisclosures, err = opendart.LinkAmendmentChains(rawDisclosures)
		if err != nil {
			logger.Error("link opendart amendment chains failed", "err", err)
			return collectExitError{code: 1, err: err}
		}
	}

	kisBarsBySym := make(map[string][]kis.DualDailyBar, len(targetSyms))
	fchartBarsBySym := make(map[string][]pit.MarketBar, len(targetSyms))
	krxRawBarsBySym := make(map[string][]pit.MarketBar, len(targetSyms))
	dartActionsBySym := make(map[string][]opendart.CorpActionEvent, len(targetSyms))
	dartActionsOKBySym := make(map[string]bool, len(targetSyms))

	hadBarFetchErr := false
	if *useKIS && len(targetSyms) > 0 {
		kc, err := getKISClient()
		if err != nil {
			logger.Error("init kis client failed", "err", err)
			return collectExitError{code: 1, err: err}
		}
		for _, sym := range targetSyms {
			mkt := resolvedMarket[sym]
			cachePath := filepath.Join(*outDir, "kis_dual", sym+".json")
			bars, err := kc.FetchDailyDualOHLCV(ctx, sym, mkt, bgnDate, endDate)
			if err != nil {
				logger.Error("kis dual fetch failed", "symbol", sym, "err", err)
				hadBarFetchErr = true
				continue
			}
			if len(bars) == 0 {
				cached, cacheErr := readCachedKISDualBarsIfPresent(cachePath)
				if cacheErr != nil {
					logger.Warn("read kis dual cache failed", "symbol", sym, "path", cachePath, "err", cacheErr)
				} else if len(cached) > 0 {
					kisBarsBySym[sym] = cached
				}
				logger.Info("kis dual returned 0 bars; preserving existing cache", "symbol", sym)
				continue
			}
			kisBarsBySym[sym] = bars
			raw, err := json.Marshal(bars)
			if err != nil {
				return collectExitError{code: 1, err: err}
			}
			if err := forward.WriteFileAtomic(cachePath, raw, 0o600); err != nil {
				logger.Error("write kis dual failed", "symbol", sym, "err", err)
				return collectExitError{code: 1, err: err}
			}
			logger.Info("kis dual bars saved", "symbol", sym, "bars", len(bars))
		}
	} else if wantStream {
		for _, sym := range targetSyms {
			cachePath := filepath.Join(*outDir, "kis_dual", sym+".json")
			cached, cacheErr := readCachedKISDualBarsIfPresent(cachePath)
			if cacheErr != nil {
				logger.Warn("read kis dual cache failed", "symbol", sym, "path", cachePath, "err", cacheErr)
			} else if len(cached) > 0 {
				kisBarsBySym[sym] = cached
			}
		}
	}

	if *useFChart && len(targetSyms) > 0 {
		fc := fchart.New(fchartBaseURL)
		for _, sym := range targetSyms {
			mkt := resolvedMarket[sym]
			cachePath := filepath.Join(*outDir, "fchart", sym+".json")
			bars, err := fc.FetchDailyAdjusted(ctx, sym, mkt, 4000, endDate)
			if err != nil {
				logger.Error("fchart fetch failed", "symbol", sym, "err", err)
				hadBarFetchErr = true
				continue
			}
			if len(bars) == 0 {
				cached, cacheErr := readCachedBarsIfPresent(cachePath)
				if cacheErr != nil {
					logger.Warn("read fchart cache failed", "symbol", sym, "path", cachePath, "err", cacheErr)
				} else if len(cached) > 0 {
					fchartBarsBySym[sym] = cached
				}
				logger.Info("fchart returned 0 bars; preserving existing cache", "symbol", sym)
				continue
			}
			fchartBarsBySym[sym] = bars
			raw, err := json.Marshal(bars)
			if err != nil {
				return collectExitError{code: 1, err: err}
			}
			if err := forward.WriteFileAtomic(cachePath, raw, 0o600); err != nil {
				logger.Error("write fchart failed", "symbol", sym, "err", err)
				return collectExitError{code: 1, err: err}
			}
			logger.Info("fchart bars saved", "symbol", sym, "bars", len(bars))
		}
	} else if wantStream {
		for _, sym := range targetSyms {
			cachePath := filepath.Join(*outDir, "fchart", sym+".json")
			cached, cacheErr := readCachedBarsIfPresent(cachePath)
			if cacheErr != nil {
				logger.Warn("read fchart cache failed", "symbol", sym, "path", cachePath, "err", cacheErr)
			} else if len(cached) > 0 {
				fchartBarsBySym[sym] = cached
			}
		}
	}

	if hadBarFetchErr {
		return collectExitError{code: 1, err: fmt.Errorf("one or more bar collection requests failed")}
	}

	if strings.TrimSpace(*krxRawDir) != "" && len(targetSyms) > 0 {
		for _, sym := range targetSyms {
			csvPath := filepath.Join(*krxRawDir, sym+".csv")
			if _, statErr := os.Stat(csvPath); statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					continue
				}
				return collectExitError{code: 1, err: statErr}
			}
			bars, err := LoadKRXRawCSV(csvPath, sym, resolvedMarket[sym], bgnDate, endDate)
			if err != nil {
				logger.Error("load krx raw csv failed", "symbol", sym, "err", err)
				return collectExitError{code: 1, err: err}
			}
			krxRawBarsBySym[sym] = bars
		}
	}

	if wantCorpActions && len(targetSyms) > 0 {
		dc, err := getDARTClient()
		if err != nil {
			logger.Error("load opendart key for corp actions failed", "err", err)
			return collectExitError{code: 1, err: err}
		}
		var corpTable map[string]opendart.CorpEntry
		for _, sym := range targetSyms {
			corpCode := corpCodeBySym[sym]
			if corpCode == "" {
				if corpTable == nil {
					corpTable, err = dc.FetchCorpCodesCached(ctx, *outDir)
					if err != nil {
						logger.Error("fetch opendart corp codes failed", "err", err)
						return collectExitError{code: 1, err: err}
					}
				}
				if entry, ok := corpTable[sym]; ok {
					corpCode = entry.CorpCode
					corpCodeBySym[sym] = corpCode
					if corpNameBySym[sym] == "" {
						corpNameBySym[sym] = entry.CorpName
					}
				}
			}
			if corpCode == "" {
				continue
			}
			corpQueryEnd := endDate
			usesFChart := *useFChart || (len(kisBarsBySym[sym]) == 0 && len(krxRawBarsBySym[sym]) == 0 && len(fchartBarsBySym[sym]) > 0)
			if usesFChart && *allowHoldout {
				todayKST := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
				if todayKST.After(corpQueryEnd) {
					corpQueryEnd = todayKST
				}
			}
			if !*allowHoldout && corpQueryEnd.After(holdoutCutoff) {
				corpQueryEnd = holdoutCutoff
			}
			actions, err := dc.FetchCorpActions(ctx, corpCode, sym, bgnDate, corpQueryEnd)
			if err != nil {
				logger.Error("fetch opendart corp actions failed", "symbol", sym, "corp_code", corpCode, "err", err)
				return collectExitError{code: 1, err: err}
			}
			dartActionsBySym[sym] = actions
			dartActionsOKBySym[sym] = true
			if *corpActions && len(actions) > 0 {
				persisted := make([]opendart.CorpActionEvent, 0, len(actions))
				for _, act := range actions {
					if !act.RceptDate.IsZero() && act.RceptDate.After(endDate) {
						continue
					}
					if !*allowHoldout && ((!act.RceptDate.IsZero() && act.RceptDate.After(holdoutCutoff)) || (!act.EffectiveDate.IsZero() && act.EffectiveDate.After(holdoutCutoff))) {
						continue
					}
					persisted = append(persisted, act)
				}
				if len(persisted) > 0 {
					raw, err := json.MarshalIndent(persisted, "", "  ")
					if err != nil {
						return collectExitError{code: 1, err: err}
					}
					actPath := filepath.Join(*outDir, "corp_actions", fmt.Sprintf("%s_%s_%s.json", sym, bgnDate.Compact(), endDate.Compact()))
					if err := forward.WriteFileAtomic(actPath, raw, 0o600); err != nil {
						return collectExitError{code: 1, err: err}
					}
				}
			}
		}
	}

	if !wantStream {
		return nil
	}

	var allRecords []StreamRecord
	reconciledBarsBySym := make(map[string][]pit.MarketBar, len(targetSyms))
	delistAvailBySym := make(map[string]timeline.UtcMicros, len(targetSyms))
	windowFinalTradingDay := instrument.PrevOrSameKRXTradingDay(endDate)
	todayKST := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
	windowNearLive := todayKST.DaysSince(windowFinalTradingDay) <= 10

	for _, sym := range targetSyms {
		mkt := resolvedMarket[sym]
		kisBars := kisBarsBySym[sym]
		krxBars := krxRawBarsBySym[sym]
		fcBars := fchartBarsBySym[sym]

		var candidateTLast timeline.Date
		switch {
		case len(kisBars) > 0:
			candidateTLast = lastActiveKISDualBarDate(kisBars)
		case len(krxBars) > 0:
			candidateTLast = lastActiveBarDate(krxBars)
		case len(fcBars) > 0:
			candidateTLast = lastActiveBarDate(fcBars)
		}

		var delist DelistInfo
		if entry, ok := fileMarketMap[sym]; ok && entry.HasDelist {
			if !entry.DelistDate.IsZero() {
				if !entry.DelistDate.After(endDate) {
					delist = DelistInfo{
						IsDelisted:   true,
						DelistDate:   entry.DelistDate,
						CashPerShare: entry.CashPerShare,
					}
				}
			} else if entry.IsDelisted && !candidateTLast.IsZero() && candidateTLast.Before(windowFinalTradingDay) {
				delist = DelistInfo{
					IsDelisted:   true,
					CashPerShare: entry.CashPerShare,
				}
			}
		}
		if !delist.IsDelisted && windowNearLive && !candidateTLast.IsZero() && candidateTLast.Before(windowFinalTradingDay) && !hasAnyBarAfterDate(kisBars, krxBars, fcBars, candidateTLast) {
			meta, hasMeta := kisMetaBySym[sym]
			if !hasMeta && *useKIS {
				kc, err := getKISClient()
				if err != nil {
					logger.Warn("kis client init failed for delist check", "symbol", sym, "err", err)
				} else if fetched, mErr := kc.FetchSymbolMeta(ctx, sym); mErr != nil {
					logger.Warn("kis symbol meta fetch failed", "symbol", sym, "err", mErr)
				} else {
					meta = fetched
					kisMetaBySym[sym] = fetched
					hasMeta = true
				}
			}
			if hasMeta && meta.IsDelisted {
				delist.IsDelisted = true
			}
		}

		bars, corpRecs, err := ReconcileSymbolTimeline(
			sym,
			mkt,
			bgnDate,
			endDate,
			kisBars,
			krxBars,
			fcBars,
			dartActionsBySym[sym],
			dartActionsOKBySym[sym],
			delist,
		)
		if err != nil {
			logger.Error("reconcile symbol timeline failed", "symbol", sym, "err", err)
			return collectExitError{code: 1, err: err}
		}
		reconciledBarsBySym[sym] = bars
		for _, b := range bars {
			rec, err := barToStreamRecord(b)
			if err != nil {
				return collectExitError{code: 1, err: err}
			}
			allRecords = append(allRecords, rec)
		}
		for _, cr := range corpRecs {
			if !cr.Date.Before(bgnDate) && !cr.Date.After(endDate) {
				allRecords = append(allRecords, cr)
				if cr.CorpAction != nil && cr.CorpAction.ActionKind == "DELIST" {
					if cr.AvailableTs.Micros() > delistAvailBySym[sym] {
						delistAvailBySym[sym] = cr.AvailableTs.Micros()
					}
				}
			}
		}
	}

	if !*allowMissingDelisted {
		var missing []string
		for _, ld := range linkedDisclosures {
			if _, ok := matchEventDisclosureFamily(ld.Item.ReportNm); !ok {
				continue
			}
			sym := ld.Item.StockCode
			fdt, err := parseFilingDate(ld.Item)
			if err != nil {
				return collectExitError{code: 1, err: err}
			}
			if !isFilingCoveredByVerifiedBars(reconciledBarsBySym[sym], delistAvailBySym[sym], fdt, ld.AvailableTs) {
				missing = append(missing, fmt.Sprintf("%s(corp_code=%s,corp_name=%s,rcept_no=%s,rcept_dt=%s)",
					sym, corpCodeBySym[sym], corpNameBySym[sym], ld.Item.RceptNo, fdt.Compact()))
			}
		}
		if len(missing) > 0 {
			err := fmt.Errorf("%w: %s", ErrSurvivorshipGap, strings.Join(missing, ", "))
			logger.Error("survivorship gate blocked stream output", "err", err)
			return collectExitError{code: 1, err: err}
		}
	}

	for _, ld := range linkedDisclosures {
		sym := ld.Item.StockCode
		fdt, err := parseFilingDate(ld.Item)
		if err != nil {
			return collectExitError{code: 1, err: err}
		}
		fam, ok := matchEventDisclosureFamily(ld.Item.ReportNm)
		if !ok {
			continue
		}
		if *allowMissingDelisted && !isFilingCoveredByVerifiedBars(reconciledBarsBySym[sym], delistAvailBySym[sym], fdt, ld.AvailableTs) {
			continue
		}
		mktStr, err := FormatMarket(resolvedMarket[sym])
		if err != nil {
			return collectExitError{code: 1, err: err}
		}
		allRecords = append(allRecords, StreamRecord{
			Kind:        "disclosure",
			Date:        fdt,
			EventTs:     ld.EventTs,
			AvailableTs: ld.AvailableTs,
			ReceivedTs:  timeline.NewReceivedTs(ld.AvailableTs.Micros()),
			Symbol:      sym,
			Market:      mktStr,
			Disclosure: &StreamDisclosure{
				Family:     fam,
				RceptNo:    ld.Item.RceptNo,
				Supersedes: ld.Supersedes,
				CorpCode:   ld.Item.CorpCode,
				CorpName:   ld.Item.CorpName,
				ReportName: ld.Item.ReportNm,
				PlainText:  ld.PlainText,
				TimeSource: ld.TimeSource,
			},
		})
	}

	for _, sr := range importedSeries {
		evUs := sr.Date.KSTDayStartMicros()
		allRecords = append(allRecords, StreamRecord{
			Kind:        "series",
			Date:        sr.Date,
			EventTs:     timeline.NewEventTs(evUs),
			AvailableTs: sr.AvailableTs,
			ReceivedTs:  timeline.NewReceivedTs(sr.AvailableTs.Micros()),
			Symbol:      sr.Symbol,
			Series: &StreamSeries{
				Series:     sr.Series,
				Unit:       sr.Unit,
				Value:      sr.Value,
				ScaleExp:   sr.ScaleExp,
				RevisionID: sr.RevisionID,
			},
		})
	}

	if err := WriteStreamJSONL(*streamOut, allRecords); err != nil {
		logger.Error("write stream jsonl failed", "path", *streamOut, "err", err)
		return collectExitError{code: 1, err: err}
	}
	logger.Info("canonical stream jsonl written", "path", *streamOut, "records", len(allRecords))
	return nil
}
