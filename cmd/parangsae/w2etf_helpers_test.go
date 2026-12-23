package main

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var w2etfMultiAsset = []string{"069500", "101280", "114260", "130680", "132030", "133690", "136340", "138230", "143850", "148070", "192090", "195930"}

var w2etfSectors = []string{"091160", "091170", "091180", "102960", "102970", "117460", "117680", "117700", "140700", "140710"}

const w2etfCash = "153130"

type w2etfStrategyCase struct {
	key    string
	assets []string
}

func w2etfCases() []w2etfStrategyCase {
	return []w2etfStrategyCase{
		{"etf_equal_weight", w2etfMultiAsset},
		{"etf_risk_parity_v2", w2etfMultiAsset},
		{"etf_tsmom_12_1", w2etfMultiAsset},
		{"etf_trend_10m", w2etfMultiAsset},
		{"etf_relative_strength", w2etfMultiAsset},
		{"etf_sector_mom_12_1", w2etfSectors},
		{"etf_sector_lowvol", w2etfSectors},
		{"etf_sector_reversal_1m", w2etfSectors},
	}
}

func (c w2etfStrategyCase) streamSymbols() []string {
	return append(append([]string(nil), c.assets...), w2etfCash)
}

type w2etfPath func(session int, d timeline.Date) int64

type w2etfStream struct {
	wp9Facts
	volume int64
}

func (w *w2etfStream) addBar(sym string, d timeline.Date, closeWon, prevWon int64) {
	w.addBarOf(instrument.MarketKRXETF, sym, d, closeWon, prevWon)
}

func (w *w2etfStream) addBarOf(mkt instrument.Market, sym string, d timeline.Date, closeWon, prevWon int64) {
	us := d.KSTMarketCloseMicros()
	w.add(timeline.FactBar, sym, us, us, pit.MarketBar{
		Date: d, Symbol: sym, Market: mkt, Session: instrument.SessionRegular,
		RawOpen: wp9Px(prevWon), RawHigh: wp9Px(max(prevWon, closeWon)), RawLow: wp9Px(min(prevWon, closeWon)),
		RawClose: wp9Px(closeWon), PrevClose: wp9Px(prevWon), Volume: wp9Qty(w.volume), VerifiedRaw: true,
	})
}

func (w *w2etfStream) addSeries(sym string, days []timeline.Date, path w2etfPath) {
	prev := path(0, days[0])
	for i, d := range days {
		cur := path(i, d)
		w.addBar(sym, d, cur, prev)
		prev = cur
	}
}

func w2etfFlat(won int64) w2etfPath {
	return func(int, timeline.Date) int64 { return won }
}

func w2etfConfig(partBps int64) engine.RunConfig {
	cash, err := fixed.CashFromInt(100_000_000)
	if err != nil {
		panic(err)
	}
	return engine.RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         cash,
		Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
		FillDelayBars:       1,
		MaxParticipationBps: fixed.NewBps(partBps),
		Accounting:          ledger.AccountingFIFO,
	}
}

func w2etfStrategy(t *testing.T, key string) engine.Strategy {
	t.Helper()
	factory, err := resolveStrategyFactory(key)
	if err != nil {
		t.Fatal(err)
	}
	return factory()
}

func w2etfRun(t *testing.T, key string, w *w2etfStream, partBps int64) *engine.RunResult {
	t.Helper()
	res, err := engine.Run(w.stream(t), w2etfStrategy(t, key), w2etfConfig(partBps))
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func w2etfHoldings(led *ledger.Ledger) map[string]int64 {
	out := make(map[string]int64)
	for sym, pos := range led.Positions {
		if !pos.Qty.IsZero() {
			out[sym] = pos.Qty.WholeInt()
		}
	}
	return out
}

func w2etfHoldingsAfter(res *engine.RunResult, d timeline.Date) map[string]int64 {
	out := make(map[string]int64)
	for _, f := range res.Fills {
		if f.Date.After(d) {
			break
		}
		if f.Side == ledger.SideBuy {
			out[f.Symbol] += f.Qty.WholeInt()
			continue
		}
		if out[f.Symbol] -= f.Qty.WholeInt(); out[f.Symbol] == 0 {
			delete(out, f.Symbol)
		}
	}
	return out
}

func w2etfDecisionDates(res *engine.RunResult) []string {
	var out []string
	for _, d := range res.Decisions {
		out = append(out, timeline.DateFromKSTMicros(d.DecisionTime.Micros()).ISO())
	}
	return out
}
