package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/secrets"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/venue/binance"
	"github.com/KimSeogyu/parangsae/internal/venue/kis"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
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
}

type portBuildOpts struct {
	env          liveEnv
	store        *secrets.Store
	reg          *spec.Registry
	specDir      string
	realmRoot    string
	cacheDir     string
	barInterval  string
	pollInterval time.Duration
	pollTimeout  time.Duration
	once         bool
	universe     []spec.InstrumentID
	boards       map[spec.InstrumentID]spec.Board
	detailTypes  []string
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
		switch realm.VenueID {
		case spec.VenueIDKRX:
			return buildKRXVenePorts(bound, realm)
		case spec.VenueIDBinance:
			return buildBinanceVenuePorts(bound, realm, marketType)
		default:
			return execution.VenuePorts{}, execution.UsageError(fmt.Sprintf("unsupported live venue %s", realm.VenueID))
		}
	}, nil
}

func withLoopbackLiveEndpoints(base *spec.Registry, specDir string, env liveEnv) (*spec.Registry, error) {
	if base == nil {
		return nil, execution.UsageError("nil spec registry")
	}
	if env.kisBaseURL == "" && env.binanceRESTURL == "" && env.binanceWSURL == "" && env.binanceWSAPIURL == "" {
		return base, nil
	}
	raw, err := loadRawSpecSlices(specDir)
	if err != nil {
		return nil, err
	}
	venues, err := patchLoopbackVenues(raw.venues, env)
	if err != nil {
		return nil, err
	}
	return spec.NewRegistry(venues, raw.instruments, raw.listings)
}

type rawSpecSlices struct {
	venues      []spec.VenueSpec
	instruments []spec.InstrumentSpec
	listings    []spec.ListingSpec
}

func loadRawSpecSlices(specDir string) (rawSpecSlices, error) {
	var fsys fs.FS
	if st, err := os.Stat(specDir); err == nil && st.IsDir() {
		fsys = os.DirFS(specDir)
	} else {
		var fErr error
		fsys, fErr = parangsae.EmbeddedMarketsFS()
		if fErr != nil {
			return rawSpecSlices{}, fErr
		}
	}
	var vf struct {
		Venues []spec.VenueSpec `json:"venues"`
	}
	var inf struct {
		Instruments []spec.InstrumentSpec `json:"instruments"`
	}
	var lf struct {
		Listings []spec.ListingSpec `json:"listings"`
	}
	if err := decodeFSJSON(fsys, "venues.json", &vf); err != nil {
		return rawSpecSlices{}, err
	}
	if err := decodeFSJSON(fsys, "instruments.json", &inf); err != nil {
		return rawSpecSlices{}, err
	}
	if err := decodeFSJSON(fsys, "listings.json", &lf); err != nil {
		return rawSpecSlices{}, err
	}
	return rawSpecSlices{venues: vf.Venues, instruments: inf.Instruments, listings: lf.Listings}, nil
}

func decodeFSJSON(fsys fs.FS, name string, dst any) error {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func patchLoopbackVenues(venues []spec.VenueSpec, env liveEnv) ([]spec.VenueSpec, error) {
	out := slices.Clone(venues)
	for i := range out {
		if out[i].VenueID == spec.VenueIDKRX && env.kisBaseURL != "" {
			if err := appendLoopbackToVenue(&out[i], env.kisBaseURL, true); err != nil {
				return nil, err
			}
		}
		if out[i].VenueID == spec.VenueIDBinance {
			if err := patchBinanceLoopback(&out[i], env); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func patchBinanceLoopback(v *spec.VenueSpec, env liveEnv) error {
	for _, raw := range []string{env.binanceRESTURL, env.binanceWSURL, env.binanceWSAPIURL} {
		if raw == "" {
			continue
		}
		if err := appendLoopbackToVenue(v, raw, false); err != nil {
			return err
		}
	}
	return nil
}

func appendLoopbackToVenue(v *spec.VenueSpec, rawURL string, withKISToken bool) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !venuehttp.IsLoopbackHost(u.Hostname()) {
		return execution.UsageError(fmt.Sprintf("invalid non-loopback test URL %q", rawURL))
	}
	v.AllowedEndpointsByEnv = maps.Clone(v.AllowedEndpointsByEnv)
	if v.AllowedEndpointsByEnv == nil {
		v.AllowedEndpointsByEnv = make(map[spec.Env][]spec.EndpointSpec)
	}
	ep := spec.EndpointSpec{Scheme: u.Scheme, Host: u.Host, Path: "/"}
	for _, envName := range []spec.Env{spec.EnvPaper, spec.EnvLive} {
		v.AllowedEndpointsByEnv[envName] = append(slices.Clone(v.AllowedEndpointsByEnv[envName]), ep)
	}
	if withKISToken {
		v.ReadOrAuthPostEndpointsByEnv = maps.Clone(v.ReadOrAuthPostEndpointsByEnv)
		if v.ReadOrAuthPostEndpointsByEnv == nil {
			v.ReadOrAuthPostEndpointsByEnv = make(map[spec.Env][]spec.EndpointSpec)
		}
		tokEP := spec.EndpointSpec{Scheme: u.Scheme, Host: u.Host, Path: "/oauth2/tokenP"}
		for _, envName := range []spec.Env{spec.EnvPaper, spec.EnvLive} {
			v.ReadOrAuthPostEndpointsByEnv[envName] = append(slices.Clone(v.ReadOrAuthPostEndpointsByEnv[envName]), tokEP)
		}
	}
	return nil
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

func filterUniverseByMarket(ids []spec.InstrumentID, marketType spec.MarketType) []spec.InstrumentID {
	out := make([]spec.InstrumentID, 0, len(ids))
	for _, id := range ids {
		if id.MarketType == marketType {
			out = append(out, id)
		}
	}
	return out
}
