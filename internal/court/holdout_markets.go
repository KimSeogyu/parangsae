package court

import (
	"cmp"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrNoSharedSymbol = errors.New("court: the holdout stream shares no tradable symbol with the development stream")

type pricedFact struct {
	symbol  string
	market  instrument.Market
	openUs  timeline.UtcMicros
	isBook  bool
	canFill bool
}

func pricedFactOf(f timeline.Fact, costMarket instrument.Market) (pricedFact, bool) {
	if sym, bar, isBar := marketBarOf(f); isBar {
		return pricedFact{
			symbol: sym, market: cmp.Or(bar.Market, costMarket), openUs: engine.BarOpenMicros(bar),
			canFill: pit.CheckKRXBarHygiene(bar, true) == pit.HygieneOK || pit.CheckKRXBarHygiene(bar, false) == pit.HygieneOK,
		}, true
	}
	sample := bookWindowSampleOf(f)
	return pricedFact{
		symbol: sample.sym, market: sample.market, openUs: f.TS.Available.Micros(),
		isBook: f.Kind != timeline.FactTradeTick,
	}, sample.ok
}

func marketKindsOf(stream *timeline.Stream, costMarket instrument.Market) map[string][]string {
	kinds := make(map[string][]string)
	for f := range factsOf(stream) {
		p, priced := pricedFactOf(f, costMarket)
		if !priced || p.market == 0 {
			continue
		}
		if kind := instrument.KindOfMarket(p.market); !slices.Contains(kinds[p.symbol], kind) {
			kinds[p.symbol] = append(kinds[p.symbol], kind)
		}
	}
	return kinds
}

func checkHoldoutMarkets(req TrialRequest, devStream *timeline.Stream) holdoutPrecheck {
	costMarket := req.Config.Costs.Market
	dev := marketKindsOf(devStream, costMarket)
	for f := range factsOf(req.HoldoutStream) {
		p, priced := pricedFactOf(f, costMarket)
		if !priced || p.market == 0 {
			continue
		}
		judged, inDev := dev[p.symbol]
		kind := instrument.KindOfMarket(p.market)
		if !inDev && !tradesInAccount(costMarket, p.market) {
			return holdoutPrecheck{
				summary:        "holdout stream adds a symbol that the account cannot trade",
				counterexample: fmt.Sprintf("%s is %s in the holdout and has no price in dev, account in %s", p.symbol, kind, ledger.MarketCurrency(costMarket)),
			}
		}
		if inDev && !slices.Contains(judged, kind) {
			return holdoutPrecheck{
				summary:        "holdout stream puts a symbol of the dev stream on another market",
				counterexample: fmt.Sprintf("%s is %s in the holdout and %s in dev", p.symbol, kind, strings.Join(judged, " and ")),
			}
		}
	}
	return holdoutPrecheck{ok: true}
}

func tradesInAccount(account, m instrument.Market) bool {
	return m != instrument.MarketCryptoPerp && ledger.MarketCurrency(m) == ledger.MarketCurrency(account)
}

func tradableSymbolsOf(stream *timeline.Stream, account instrument.Market) iter.Seq[string] {
	return func(yield func(string) bool) {
		for f := range factsOf(stream) {
			p, priced := pricedFactOf(f, account)
			tradable := priced && (p.canFill || p.isBook) && tradesInAccount(account, cmp.Or(p.market, account))
			if tradable && !yield(p.symbol) {
				return
			}
		}
	}
}

func CheckSharedSymbol(req TrialRequest) error {
	if req.HoldoutStream == nil {
		return nil
	}
	account, judged := req.Config.Costs.Market, make(map[string]bool)
	for sym := range tradableSymbolsOf(engine.FilterDevStream(req.Stream, req.Config.HoldoutStart), account) {
		judged[sym] = true
	}
	first, unseen := "", make(map[string]bool)
	for sym := range tradableSymbolsOf(req.HoldoutStream, account) {
		if judged[sym] {
			return nil
		}
		first, unseen[sym] = cmp.Or(first, sym), true
	}
	err := fmt.Errorf("%w: %d tradable symbols in development, first other symbol in the holdout %q", ErrNoSharedSymbol, len(judged), first)
	if !req.SelectsByFilings {
		return err
	}
	if hasFilingOf(req.HoldoutStream, unseen) {
		return nil
	}
	return fmt.Errorf("%w, and none of the %d tradable symbols in the holdout has a filing there", err, len(unseen))
}

func hasFilingOf(stream *timeline.Stream, symbols map[string]bool) bool {
	for f := range factsOf(stream) {
		if f.Kind == timeline.FactDisclosure && symbols[f.Symbol] {
			return true
		}
	}
	return false
}

func anyOrderCanFill(stream *timeline.Stream, cfg engine.RunConfig) bool {
	chances, hasBook := make(map[string]int), make(map[string]bool)
	var firstDecisionUs timeline.UtcMicros
	for f := range factsOf(stream) {
		firstDecisionUs = cmp.Or(firstDecisionUs, f.TS.Available.Micros())
		p, priced := pricedFactOf(f, cfg.Costs.Market)
		if !priced || !tradesInAccount(cfg.Costs.Market, cmp.Or(p.market, cfg.Costs.Market)) {
			continue
		}
		hasBook[p.symbol] = hasBook[p.symbol] || p.isBook
		if p.openUs <= firstDecisionUs {
			continue
		}
		chances[p.symbol]++
		if chances[p.symbol] > cfg.FillDelayBars && (p.canFill || hasBook[p.symbol]) {
			return true
		}
	}
	return false
}
