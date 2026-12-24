package court

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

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
