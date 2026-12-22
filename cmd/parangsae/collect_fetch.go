package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"

	"parangsae/internal/broker/kis"
	"parangsae/internal/execution"
	"parangsae/internal/forward"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

type collectState struct {
	opt              collectOptions
	env              collectEnv
	store            *secrets.Store
	logger           *slog.Logger
	bgnDate          timeline.Date
	endDate          timeline.Date
	holdoutCutoff    timeline.Date
	collectStartUs   timeline.UtcMicros
	lastFinalSession timeline.Date
	dartBaseURL      string
	fchartBaseURL    string
	dartClient       *opendart.Client
	kisClient        *kis.Client
	kisInitAttempted bool
	explicitSyms     []string
	explicitSymSet   map[string]bool
	explicitMkts     map[string]instrument.Market
	fileMarketMap    map[string]marketMapEntry
	detailTypes      []string
	wantStream       bool
	wantDocs         bool
	wantCorpActions  bool
	importedSeries   []pit.SeriesRecord
	matchedFilings   []opendart.ListItem
	filingMktBySym   map[string]instrument.Market
	corpCodeBySym    map[string]string
	corpNameBySym    map[string]string
	targetSyms       []string
	resolvedMarket   map[string]instrument.Market
	kisMetaBySym     map[string]kis.SymbolMeta
	linkedDocs       []opendart.RawDisclosure
	kisBarsBySym     map[string][]kis.DualDailyBar
	fchartBarsBySym  map[string][]pit.MarketBar
	krxRawBarsBySym  map[string][]pit.MarketBar
	dartActionsBySym map[string][]opendart.CorpActionEvent
	dartActionsOK    map[string]bool
	fchartRecBySym   map[string]barCacheRecord
}

func (cs *collectState) getDARTClient() (*opendart.Client, error) {
	if cs.dartClient != nil {
		return cs.dartClient, nil
	}
	key, err := opendart.LoadKeyFromStore(cs.store)
	if err != nil {
		return nil, err
	}
	cs.dartClient = opendart.New(key, cs.dartBaseURL)
	return cs.dartClient, nil
}

func (cs *collectState) getKISClient() (*kis.Client, error) {
	if cs.kisClient != nil {
		return cs.kisClient, nil
	}
	if cs.kisInitAttempted {
		return nil, kis.ErrMissingCreds
	}
	cs.kisInitAttempted = true
	cfg, err := kis.LoadConfigFromStore(cs.store, execution.ModePaper)
	if err != nil {
		return nil, err
	}
	if cs.env.kisBaseURL != "" {
		cfg.BaseURL = cs.env.kisBaseURL
	}
	if cs.env.kisTokenCachePath != "" {
		cfg.TokenCachePath = cs.env.kisTokenCachePath
	}
	c, err := kis.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	cs.kisClient = c
	return cs.kisClient, nil
}

func filterDARTItemsBySymbols(items []opendart.ListItem, symSet map[string]bool) []opendart.ListItem {
	if len(symSet) == 0 {
		return items
	}
	filtered := make([]opendart.ListItem, 0, len(items))
	for _, it := range items {
		if symSet[strings.TrimSpace(it.StockCode)] {
			filtered = append(filtered, it)
		}
	}
	return filtered
}

func (*collectState) appendUniqueDARTItems(dst []opendart.ListItem, filtered []opendart.ListItem, seenRcept map[string]bool) []opendart.ListItem {
	for _, it := range filtered {
		rceptNo := strings.TrimSpace(it.RceptNo)
		if rceptNo != "" {
			if seenRcept[rceptNo] {
				continue
			}
			seenRcept[rceptNo] = true
		}
		dst = append(dst, it)
	}
	return dst
}

func (cs *collectState) saveDARTListFile(dtTy string, filtered []opendart.ListItem) error {
	raw, err := json.MarshalIndent(filtered, "", "  ")
	if err != nil {
		cs.logger.Error("marshal dart list failed", "err", err)
		return collectExitError{code: 1, err: err}
	}
	outPath := filepath.Join(cs.opt.outDir, fmt.Sprintf("dart_%s_%s_%s.json", strings.ToLower(dtTy), cs.bgnDate.Compact(), cs.endDate.Compact()))
	if err := forward.WriteFileAtomic(outPath, raw, 0o600); err != nil {
		cs.logger.Error("write dart list failed", "err", err)
		return collectExitError{code: 1, err: err}
	}
	cs.logger.Info("opendart list collected", "detail_ty", dtTy, "count", len(filtered), "path", outPath)
	return nil
}

func (cs *collectState) fetchDARTLists(ctx context.Context) ([]opendart.ListItem, error) {
	if len(cs.detailTypes) == 0 {
		return nil, nil
	}
	dc, err := cs.getDARTClient()
	if err != nil {
		cs.logger.Error("load opendart key failed", "err", err)
		return nil, collectExitError{code: 1, err: err}
	}
	var allItems []opendart.ListItem
	seenRcept := make(map[string]bool)
	for _, dtTy := range cs.detailTypes {
		items, err := dc.FetchListRange(ctx, cs.bgnDate, cs.endDate, dtTy)
		if err != nil {
			cs.logger.Error("opendart list fetch failed", "detail_ty", dtTy, "err", err)
			return nil, collectExitError{code: 1, err: err}
		}
		filtered := filterDARTItemsBySymbols(items, cs.explicitSymSet)
		if err := cs.saveDARTListFile(dtTy, filtered); err != nil {
			return nil, err
		}
		allItems = cs.appendUniqueDARTItems(allItems, filtered, seenRcept)
	}
	return allItems, nil
}

func (cs *collectState) processDARTListItem(it opendart.ListItem) {
	sym := strings.TrimSpace(it.StockCode)
	if sym == "" || opendart.ValidateKRXSymbol(sym) != nil {
		return
	}
	if strings.TrimSpace(it.CorpCls) == "N" || strings.Contains(it.Rm, "넥") {
		return
	}
	if len(cs.explicitSyms) > 0 && !cs.explicitSymSet[sym] {
		return
	}
	it.StockCode = sym
	it.RceptNo = strings.TrimSpace(it.RceptNo)
	it.CorpCode = strings.TrimSpace(it.CorpCode)
	it.CorpName = strings.TrimSpace(it.CorpName)
	if mkt, ok := opendart.ResolveMarketFromFiling(it.CorpCls, it.Rm); ok {
		cs.filingMktBySym[sym] = mkt
	}
	if opendart.ValidateCorpCode(it.CorpCode) == nil {
		cs.corpCodeBySym[sym] = it.CorpCode
	}
	if it.CorpName != "" {
		cs.corpNameBySym[sym] = it.CorpName
	}
	if _, matched := matchEventDisclosureFamily(it.ReportNm); matched {
		cs.matchedFilings = append(cs.matchedFilings, it)
	}
}

func (cs *collectState) classifyDARTFilings(allItems []opendart.ListItem) {
	cs.filingMktBySym = make(map[string]instrument.Market)
	cs.corpCodeBySym = make(map[string]string)
	cs.corpNameBySym = make(map[string]string)
	for _, it := range allItems {
		cs.processDARTListItem(it)
	}
	if len(cs.explicitSyms) > 0 {
		cs.targetSyms = append([]string(nil), cs.explicitSyms...)
		return
	}
	seenSym := make(map[string]bool)
	for _, it := range cs.matchedFilings {
		if !seenSym[it.StockCode] {
			seenSym[it.StockCode] = true
			cs.targetSyms = append(cs.targetSyms, it.StockCode)
		}
	}
	sort.Strings(cs.targetSyms)
}

func (cs *collectState) lookupSymbolMarket(ctx context.Context, sym string) (instrument.Market, error) {
	if m, ok := cs.explicitMkts[sym]; ok && m != 0 {
		return m, nil
	}
	if entry, ok := cs.fileMarketMap[sym]; ok && entry.Market != 0 {
		return entry.Market, nil
	}
	if m, ok := cs.filingMktBySym[sym]; ok && m != 0 {
		return m, nil
	}
	kc, err := cs.getKISClient()
	if err != nil {
		err = fmt.Errorf("unresolved market for symbol %s (no --symbols suffix, --market-map, OpenDART corp_cls, or KIS credentials): %w", sym, err)
		cs.logger.Error("resolve symbol market failed", "symbol", sym, "err", err)
		return 0, collectExitError{code: 1, err: err}
	}
	meta, err := kc.FetchSymbolMeta(ctx, sym)
	if err != nil {
		err = fmt.Errorf("unresolved market for symbol %s: %w", sym, err)
		cs.logger.Error("resolve symbol market via kis failed", "symbol", sym, "err", err)
		return 0, collectExitError{code: 1, err: err}
	}
	cs.kisMetaBySym[sym] = meta
	return meta.Market, nil
}

func (cs *collectState) resolveSymbolMarkets(ctx context.Context) error {
	cs.resolvedMarket = make(map[string]instrument.Market, len(cs.targetSyms))
	cs.kisMetaBySym = make(map[string]kis.SymbolMeta)
	needSymbolWork := cs.opt.useKIS || cs.opt.useFChart || strings.TrimSpace(cs.opt.krxRawDir) != "" || cs.wantCorpActions || cs.wantStream
	if !needSymbolWork || len(cs.targetSyms) == 0 {
		return nil
	}
	for _, sym := range cs.targetSyms {
		mkt, err := cs.lookupSymbolMarket(ctx, sym)
		if err != nil {
			return err
		}
		if !instrument.IsKRXExchangeMarket(mkt) {
			err := fmt.Errorf("unresolved KRX market for symbol %s", sym)
			cs.logger.Error("unresolved KRX market", "symbol", sym)
			return collectExitError{code: 1, err: err}
		}
		cs.resolvedMarket[sym] = mkt
	}
	return nil
}

func (cs *collectState) fetchAndLinkDocs(ctx context.Context) error {
	if !cs.wantDocs || len(cs.matchedFilings) == 0 {
		return nil
	}
	dc, err := cs.getDARTClient()
	if err != nil {
		cs.logger.Error("load opendart key for docs failed", "err", err)
		return collectExitError{code: 1, err: err}
	}
	docDir := filepath.Join(cs.opt.outDir, "dart_docs")
	rawDisclosures := make([]opendart.RawDisclosure, 0, len(cs.matchedFilings))
	for _, it := range cs.matchedFilings {
		zipPath, err := dc.FetchDocumentZipCached(ctx, it.RceptNo, docDir)
		if errors.Is(err, opendart.ErrDocumentNotFound) {
			cs.logger.Info("skipping opendart filing without xml document", "rcept_no", it.RceptNo, "report_nm", it.ReportNm)
			continue
		}
		if err != nil {
			cs.logger.Error("fetch opendart document zip failed", "rcept_no", it.RceptNo, "err", err)
			return collectExitError{code: 1, err: err}
		}
		plainText, err := opendart.ReadZipPlainText(zipPath)
		if err != nil {
			cs.logger.Error("read opendart document zip failed", "rcept_no", it.RceptNo, "err", err)
			return collectExitError{code: 1, err: err}
		}
		rawDisclosures = append(rawDisclosures, opendart.RawDisclosure{Item: it, PlainText: plainText})
	}
	linked, err := opendart.LinkAmendmentChains(rawDisclosures)
	if err != nil {
		cs.logger.Error("link opendart amendment chains failed", "err", err)
		return collectExitError{code: 1, err: err}
	}
	cs.linkedDocs = linked
	return nil
}
