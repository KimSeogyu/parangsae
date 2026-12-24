package court

import (
	"cmp"
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrRefusedBeforeTrial = errors.New("court: refused before a trial was recorded")

func refuseHopelessTrial(req TrialRequest, ctx judgeContext) error {
	err := checkIdleRun(ctx)
	if err == nil && ctx.trialLog.path != "" {
		err = cmp.Or(checkTradableSymbol(req, ctx.devStream), checkBenchmark(req, ctx.devStream))
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrRefusedBeforeTrial, err)
	}
	return nil
}

func checkIdleRun(ctx judgeContext) error {
	cash, rateBps := fixed.FormatDecimal(ctx.devCfg.InitialCash.Ticks()), ctx.devCfg.IdleCashRateBps.Int64()
	if ctx.devCfg.InitialCash.Ticks() <= 0 {
		return fmt.Errorf("initial cash %s is not above zero", cash)
	}
	if rateBps < 0 {
		return fmt.Errorf("idle cash rate %d bps is negative", rateBps)
	}
	if _, err := engine.Run(ctx.devStream, idleStrategy{}, ctx.devCfg); err != nil {
		return fmt.Errorf("the development period cannot be replayed even without an order, with initial cash %s and an idle cash rate of %d bps: %w", cash, rateBps, err)
	}
	return nil
}

func checkTradableSymbol(req TrialRequest, devStream *timeline.Stream) error {
	account := req.Config.Costs.Market
	for range tradableSymbolsOf(devStream, account) {
		return nil
	}
	first := "no symbol has a price"
	for f := range factsOf(devStream) {
		if p, priced := pricedFactOf(f, account); priced {
			first = "the first symbol with a price is " + instrument.SymbolOfKind(p.symbol, cmp.Or(p.market, account))
			break
		}
	}
	return fmt.Errorf("an account of cost market %s can trade nothing in the development period, which ends before HoldoutStart and needs a verified bar with volume or a book: %s",
		costMarketName(account), first)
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
