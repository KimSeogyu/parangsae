package main

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/binance"
	"github.com/KimSeogyu/parangsae/internal/venue/hyperliquid"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
)

type liveEnv struct {
	ctx             context.Context
	portFactory     execution.PortFactory
	alertSink       execution.AlertSink
	store           *secrets.Store
	registry        *spec.Registry
	kisBaseURL      string
	openDARTBaseURL string
	binanceRESTURL  string
	binanceWSURL    string
	binanceWSAPIURL string
	hlRESTURL       string
	hlWSURL         string
}

type portBuildOpts struct {
	env            liveEnv
	store          *secrets.Store
	reg            *spec.Registry
	specDir        string
	realmRoot      string
	cacheDir       string
	barInterval    string
	pollInterval   time.Duration
	pollTimeout    time.Duration
	once           bool
	universe       []spec.InstrumentID
	boards         map[spec.InstrumentID]spec.Board
	realmUniverses map[spec.Realm][]spec.InstrumentID
	realmBoards    map[spec.Realm]map[spec.InstrumentID]spec.Board
	detailTypes    []string
}

func buildLivePortFactory(opts portBuildOpts) (execution.PortFactory, error) {
	if opts.env.portFactory != nil {
		return opts.env.portFactory, nil
	}
	store := opts.store
	if store == nil {
		store = opts.env.store
	}
	if store == nil {
		store = secrets.Load()
	}
	reg, err := withLoopbackLiveEndpoints(opts.reg, opts.specDir, opts.env)
	if err != nil {
		return nil, err
	}
	bound := opts
	bound.store = store
	bound.reg = reg
	return func(realm spec.Realm, marketType spec.MarketType) (execution.VenuePorts, error) {
		scoped := scopePortOptsForRealm(bound, realm)
		switch realm.VenueID {
		case spec.VenueIDKRX:
			return buildKRXVenePorts(scoped, realm)
		case spec.VenueIDBinance:
			return buildBinanceVenuePorts(scoped, realm, marketType)
		case spec.VenueIDHyperliquid:
			return buildHyperliquidVenuePorts(scoped, realm, marketType)
		default:
			return execution.VenuePorts{}, execution.UsageError(fmt.Sprintf("unsupported live venue %s", realm.VenueID))
		}
	}, nil
}

func scopePortOptsForRealm(opts portBuildOpts, realm spec.Realm) portBuildOpts {
	if len(opts.realmUniverses) == 0 && len(opts.realmBoards) == 0 {
		return opts
	}
	out := opts
	if ids, ok := opts.realmUniverses[realm]; ok {
		out.universe = ids
	} else {
		out.universe = nil
	}
	if bm, ok := opts.realmBoards[realm]; ok {
		out.boards = bm
	} else {
		out.boards = nil
	}
	return out
}

func buildKRXVenePorts(opts portBuildOpts, realm spec.Realm) (execution.VenuePorts, error) {
	cfg, err := kis.LoadTradingConfigFromStore(opts.store, realm)
	if err != nil {
		return execution.VenuePorts{}, execution.UsageError(err.Error())
	}
	cfg.Registry = opts.reg
	cfg.PollInterval = opts.pollInterval
	cfg.HTTPTimeout = opts.pollTimeout
	cfg.Once = opts.once
	cfg.Universe = slices.Clone(opts.universe)
	cfg.Boards = maps.Clone(opts.boards)
	if opts.env.kisBaseURL != "" {
		cfg.BaseURL = opts.env.kisBaseURL
	}
	client, err := kis.NewClient(cfg)
	if err != nil {
		return execution.VenuePorts{}, execution.UsageError(err.Error())
	}
	var feed execution.FeedEventSource = client
	if len(opts.detailTypes) > 0 {
		dartFeed, err := buildOpenDARTLiveFeed(opts, realm)
		if err != nil {
			return execution.VenuePorts{}, err
		}
		feed = &muxFeedSource{primary: client, secondary: dartFeed, once: opts.once}
	}
	return execution.VenuePorts{Exec: client, Feed: feed}, nil
}

func buildOpenDARTLiveFeed(opts portBuildOpts, realm spec.Realm) (*opendart.LiveFeed, error) {
	key, err := opendart.LoadKeyFromStore(opts.store)
	if err != nil {
		return nil, execution.UsageError(err.Error())
	}
	syms := make([]string, 0, len(opts.universe))
	seen := make(map[string]bool, len(opts.universe))
	dartBoards := make(map[string]spec.Board, len(opts.universe))
	for _, id := range opts.universe {
		if id.VenueID != spec.VenueIDKRX || seen[id.NativeSymbol] {
			continue
		}
		seen[id.NativeSymbol] = true
		syms = append(syms, id.NativeSymbol)
		if b := opts.boards[id]; b != "" {
			dartBoards[id.NativeSymbol] = b
		}
	}
	cacheDir := strings.TrimSpace(opts.cacheDir)
	if cacheDir == "" {
		cacheDir = filepath.Join(opts.realmRoot, string(realm.Env), string(realm.VenueID), realm.AccountID, "dart_docs")
	}
	client := opendart.New(key, opts.env.openDARTBaseURL)
	return opendart.NewLiveFeed(opendart.LiveFeedConfig{
		Client:       client,
		CacheDir:     cacheDir,
		DetailTypes:  opts.detailTypes,
		Symbols:      syms,
		Boards:       dartBoards,
		PollInterval: opts.pollInterval,
		CorpActions:  true,
	})
}

func buildBinanceVenuePorts(opts portBuildOpts, realm spec.Realm, marketType spec.MarketType) (execution.VenuePorts, error) {
	if marketType != spec.MarketSpot && marketType != spec.MarketPerp {
		return execution.VenuePorts{}, execution.UsageError(fmt.Sprintf("BINANCE requires spot or perp market_type, got %q", marketType))
	}
	cfg, err := binance.LoadConfigFromStore(opts.store, realm, marketType, opts.reg)
	if err != nil {
		return execution.VenuePorts{}, execution.UsageError(err.Error())
	}
	cfg.Universe = filterUniverseByMarket(opts.universe, marketType)
	cfg.BarInterval = opts.barInterval
	cfg.HTTPTimeout = opts.pollTimeout
	cfg.EnableMarkPrice = marketType == spec.MarketPerp
	if opts.env.binanceRESTURL != "" {
		cfg.RESTBaseURL = opts.env.binanceRESTURL
	}
	if opts.env.binanceWSURL != "" {
		cfg.WSBaseURL = opts.env.binanceWSURL
	}
	if opts.env.binanceWSAPIURL != "" {
		cfg.WSAPIBaseURL = opts.env.binanceWSAPIURL
	}
	ports, err := binance.NewVenuePorts(cfg)
	if err != nil {
		return execution.VenuePorts{}, execution.UsageError(err.Error())
	}
	if opts.once && ports.Feed != nil {
		ports.Feed = &onceFeedSource{inner: ports.Feed}
	}
	return ports, nil
}

func buildHyperliquidVenuePorts(opts portBuildOpts, realm spec.Realm, marketType spec.MarketType) (execution.VenuePorts, error) {
	if marketType != "" && marketType != spec.MarketPerp {
		return execution.VenuePorts{}, execution.UsageError(fmt.Sprintf("HYPERLIQUID requires perp market_type, got %q", marketType))
	}
	cfg, err := hyperliquid.LoadConfigFromStore(opts.store, realm, spec.MarketPerp, opts.reg)
	if err != nil {
		return execution.VenuePorts{}, execution.UsageError(err.Error())
	}
	cfg.Universe = filterUniverseByMarket(opts.universe, spec.MarketPerp)
	cfg.BarInterval = opts.barInterval
	cfg.HTTPTimeout = opts.pollTimeout
	if opts.env.hlRESTURL != "" {
		cfg.RESTBaseURL = opts.env.hlRESTURL
	}
	if opts.env.hlWSURL != "" {
		cfg.WSBaseURL = opts.env.hlWSURL
	}
	ports, err := hyperliquid.NewVenuePorts(cfg)
	if err != nil {
		return execution.VenuePorts{}, execution.UsageError(err.Error())
	}
	if opts.once && ports.Feed != nil {
		ports.Feed = &onceFeedSource{inner: ports.Feed}
	}
	return ports, nil
}

func filterUniverseByMarket(ids []spec.InstrumentID, marketType spec.MarketType) []spec.InstrumentID {
	out := make([]spec.InstrumentID, 0, len(ids))
	for _, id := range ids {
		if id.MarketType == marketType {
			out = append(out, id)
		}
	}
	return out
}
