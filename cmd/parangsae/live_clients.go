package main

import (
	"log/slog"
	"strings"

	"parangsae/internal/broker/kis"
	"parangsae/internal/execution"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/secrets"
)

type liveVenueClients struct {
	port     execution.ExecutionPort
	quotes   liveQuoteProvider
	bars     liveBarProvider
	holdings liveHoldingsVerifier
	release  func() error
}

func liveKISConfig(opt liveCLIOptions, store *secrets.Store, mode execution.Mode) (kis.Config, error) {
	cfg, err := kis.LoadConfigFromStore(store, mode)
	if err != nil {
		return kis.Config{}, err
	}
	if base := strings.TrimSpace(opt.kisBaseURL); base != "" {
		cfg.BaseURL = base
	}
	return cfg, nil
}

func initKISClients(s *liveSession, store *secrets.Store) (liveVenueClients, int) {
	kisCfg, err := liveKISConfig(s.opt, store, s.cfg.mode)
	if err != nil {
		s.logger.Error("load kis config failed", "err", err)
		return liveVenueClients{}, 1
	}
	client, err := kis.NewClient(kisCfg)
	if err != nil {
		s.logger.Error("init kis client failed", "err", err)
		return liveVenueClients{}, 1
	}
	return liveVenueClients{port: client, quotes: client, bars: client}, 0
}

func initVenueClients(s *liveSession, store *secrets.Store) (liveVenueClients, int) {
	if s.cfg.venue == liveVenueSim {
		return initSimClients(s, store)
	}
	return initKISClients(s, store)
}

func initDARTClient(opt liveCLIOptions, store *secrets.Store, logger *slog.Logger) (*opendart.Client, bool) {
	dartKey, err := opendart.LoadKeyFromStore(store)
	if err != nil {
		logger.Error("load opendart key failed", "err", err)
		return nil, false
	}
	effDartURL := strings.TrimSpace(opt.dartBaseURL)
	if effDartURL == "" {
		if res, ok := store.Lookup("OPENDART_BASE_URL"); ok {
			effDartURL = res.Value
		}
	}
	return opendart.New(dartKey, effDartURL), true
}
