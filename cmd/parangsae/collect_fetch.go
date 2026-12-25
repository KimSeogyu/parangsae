package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

type collectState struct {
	opt              collectOptions
	env              collectEnv
	store            *secrets.Store
	registry         *spec.Registry
	logger           *slog.Logger
	bgnDate          timeline.Date
	endDate          timeline.Date
	holdoutStart     timeline.Date
	holdoutEnd       timeline.Date
	collectStartUs   timeline.UtcMicros
	lastFinalSession timeline.Date
	dartBaseURL      string
	fchartBaseURL    string
	dartClient       *opendart.Client
	kisClient        *kis.QuoteClient
	kisInitAttempted bool
	explicitSyms     []string
	explicitSymSet   map[string]bool
	explicitBoards   map[string]spec.Board
	fileMarketMap    map[string]marketMapEntry
	detailTypes      []string
	wantDataset      bool
	wantDocs         bool
	wantCorpActions  bool
	importedSeries   []timeline.SeriesPayload
	matchedFilings   []opendart.ListItem
	filingBoardBySym map[string]spec.Board
	unlistedFilers   map[string]bool
	corpCodeBySym    map[string]string
	corpNameBySym    map[string]string
	selection        collectSelection
	eventSpans       map[string][]sessionSpan
	filteredReports  map[string]int
	targetSyms       []string
	resolvedBoard    map[string]spec.Board
	kisMetaBySym     map[string]kis.SymbolMeta
	linkedDocs       []opendart.RawDisclosure
	kisBarsBySym     map[string][]kis.DualDailyBar
	fchartBarsBySym  map[string][]timeline.BarPayload
	krxRawBarsBySym  map[string][]timeline.BarPayload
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

func loopbackKRXRegistry(base *spec.Registry, rawURL string) (*spec.Registry, error) {
	u, err := url.Parse(rawURL)
	if err != nil || !venuehttp.IsLoopbackHost(u.Hostname()) || base == nil {
		return base, nil
	}
	v, err := base.Venue(spec.VenueIDKRX)
	if err != nil {
		return base, nil
	}
	v.AllowedEndpointsByEnv = maps.Clone(v.AllowedEndpointsByEnv)
	if v.AllowedEndpointsByEnv == nil {
		v.AllowedEndpointsByEnv = make(map[spec.Env][]spec.EndpointSpec)
	}
	v.AllowedEndpointsByEnv[spec.EnvLive] = append(slices.Clone(v.AllowedEndpointsByEnv[spec.EnvLive]), spec.EndpointSpec{
		Scheme: u.Scheme, Host: u.Host, Path: "/",
	})
	v.ReadOrAuthPostEndpointsByEnv = maps.Clone(v.ReadOrAuthPostEndpointsByEnv)
	if v.ReadOrAuthPostEndpointsByEnv == nil {
		v.ReadOrAuthPostEndpointsByEnv = make(map[spec.Env][]spec.EndpointSpec)
	}
	v.ReadOrAuthPostEndpointsByEnv[spec.EnvLive] = append(slices.Clone(v.ReadOrAuthPostEndpointsByEnv[spec.EnvLive]), spec.EndpointSpec{
		Scheme: u.Scheme, Host: u.Host, Path: "/oauth2/tokenP",
	})
	return spec.NewRegistry([]spec.VenueSpec{v}, nil, nil)
}

func (cs *collectState) getKISClient() (*kis.QuoteClient, error) {
	if cs.kisClient != nil {
		return cs.kisClient, nil
	}
	if cs.kisInitAttempted {
		return nil, kis.ErrMissingCreds
	}
	cs.kisInitAttempted = true
	cfg, err := kis.LoadQuoteConfigFromStore(cs.store)
	if err != nil {
		return nil, err
	}
	cfg.Registry = cs.registry
	if cs.env.kisBaseURL != "" {
		cfg.BaseURL = cs.env.kisBaseURL
		if cfg.Registry, err = loopbackKRXRegistry(cs.registry, cs.env.kisBaseURL); err != nil {
			return nil, err
		}
	}
	if cs.env.kisTokenCachePath != "" {
		cfg.TokenCachePath = cs.env.kisTokenCachePath
	}
	c, err := kis.NewQuoteClient(cfg)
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
	outPath := filepath.Join(cs.opt.cacheDir, fmt.Sprintf("dart_%s_%s_%s.json", strings.ToLower(dtTy), cs.bgnDate.Compact(), cs.endDate.Compact()))
	if err := opendart.WriteCacheFile(outPath, raw); err != nil {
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

func (cs *collectState) fetchAndLinkDocs(ctx context.Context) error {
	if !cs.wantDocs || len(cs.matchedFilings) == 0 {
		return nil
	}
	dc, err := cs.getDARTClient()
	if err != nil {
		cs.logger.Error("load opendart key for docs failed", "err", err)
		return collectExitError{code: 1, err: err}
	}
	docDir := filepath.Join(cs.opt.cacheDir, "dart_docs")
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
