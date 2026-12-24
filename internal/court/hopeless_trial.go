package court

import (
	"cmp"
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrRefusedBeforeTrial = errors.New("court: refused before a trial was recorded")

func checkRunConfig(cfg engine.RunConfig) error {
	empty, err := timeline.NewStream(nil)
	if err != nil {
		return err
	}
	cfg.SealHoldout()
	_, err = engine.Run(empty, idleStrategy{}, cfg)
	return err
}

func refuseHopelessTrial(req TrialRequest, devStream *timeline.Stream) error {
	err := checkIdleAccount(req, devStream)
	if err == nil && req.TrialLog.path != "" {
		err = cmp.Or(checkAccountCurrency(req, devStream), checkBenchmark(req, devStream))
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRefusedBeforeTrial, err)
	}
	return nil
}

func checkIdleAccount(req TrialRequest, devStream *timeline.Stream) error {
	cfg := req.Config
	if cfg.InitialCash.Ticks() <= 0 {
		return fmt.Errorf("initial cash %s is not above zero", fixed.FormatDecimal(cfg.InitialCash.Ticks()))
	}
	account := ledger.New(cfg.InitialCash, cfg.Accounting)
	if err := account.VerifyConservation(nil); err != nil {
		return err
	}
	if err := accrueOverDatesOf(devStream, account, cfg.IdleCashRateBps); err != nil {
		return fmt.Errorf("initial cash %s cannot earn an idle cash rate of %d bps over the development period: %w",
			fixed.FormatDecimal(cfg.InitialCash.Ticks()), cfg.IdleCashRateBps.Int64(), err)
	}
	return nil
}

func accrueOverDatesOf(stream *timeline.Stream, account *ledger.Ledger, rateBps fixed.Bps) error {
	if err := account.AccrueIdleCashInterest(rateBps, 0); err != nil {
		return err
	}
	var last timeline.Date
	for _, step := range stream.DecisionTimes() {
		today := timeline.DateFromKSTMicros(step.Micros())
		if !last.IsZero() && today.After(last) {
			if err := account.AccrueIdleCashInterest(rateBps, today.DaysSince(last)); err != nil {
				return err
			}
		}
		last = today
	}
	return nil
}

func checkAccountCurrency(req TrialRequest, devStream *timeline.Stream) error {
	account := req.Config.Costs.Market
	foreign := ""
	for f := range factsOf(devStream) {
		p, priced := pricedFactOf(f, account)
		if !priced {
			continue
		}
		market := cmp.Or(p.market, account)
		if tradesInAccount(account, market) {
			return nil
		}
		foreign = cmp.Or(foreign, instrument.SymbolOfKind(p.symbol, market))
	}
	if foreign == "" {
		return nil
	}
	return fmt.Errorf("no symbol of the development stream can be traded in an account of cost market %s, the first is %s", costMarketName(account), foreign)
}

func checkBenchmark(req TrialRequest, devStream *timeline.Stream) error {
	symbol := strings.TrimSpace(req.BenchmarkSymbol)
	if req.Track != TrackBetaAudit || symbol == "" {
		return nil
	}
	if n := len(extractBenchmarkCloses(devStream, symbol)); n < minBenchmarkSessions {
		return fmt.Errorf("benchmark %q has %d verified closes in the development stream (< %d required)", symbol, n, minBenchmarkSessions)
	}
	return nil
}
