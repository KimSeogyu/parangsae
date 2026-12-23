package main

import (
	"log/slog"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/secrets"
)

type liveVenueClients struct {
	port     execution.ExecutionPort
	quotes   liveQuoteProvider
	bars     liveBarProvider
	holdings liveHoldingsVerifier
	orphans  liveOrphanSettler
	release  func() error
}

func initKISClients(s *liveSession, store *secrets.Store) (liveVenueClients, int) {
	kisCfg, err := kis.LoadConfigFromStore(store, s.opt.mode.exec)
	if err != nil {
		s.logger.Error("load kis config failed", "err", err)
		return liveVenueClients{}, 1
	}
	if base := strings.TrimSpace(s.opt.kisBaseURL); base != "" {
		kisCfg.BaseURL = base
	}
	client, err := kis.NewClient(kisCfg)
	if err != nil {
		s.logger.Error("init kis client failed", "err", err)
		return liveVenueClients{}, 1
	}
	return liveVenueClients{port: client, quotes: client, bars: client}, 0
}

func initVenueClients(s *liveSession, store *secrets.Store) (liveVenueClients, int) {
	if s.opt.mode.venue == liveVenueSim {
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
