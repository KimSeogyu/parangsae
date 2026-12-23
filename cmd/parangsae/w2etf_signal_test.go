package main

import (
	"maps"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (w *w2etfStream) addIdleBar(sym string, d timeline.Date, quoteWon int64) {
	us := d.KSTMarketCloseMicros()
	px := wp9Px(quoteWon)
	w.add(timeline.FactBar, sym, us, us, pit.MarketBar{
		Date: d, Symbol: sym, Market: instrument.MarketKRXETF, Session: instrument.SessionRegular,
		RawOpen: px, RawHigh: px, RawLow: px, RawClose: px, PrevClose: px, IsHalted: true,
	})
}

func w2etfWavePath(amplitudeWon int64) w2etfPath {
	return func(session int, _ timeline.Date) int64 { return 10_000 + amplitudeWon*int64(session%4) }
}

func w2etfReturnsOf(closes []int64) []float64 {
	out := make([]float64, 0, len(closes)-1)
	for i := 1; i < len(closes); i++ {
		out = append(out, float64(closes[i])/float64(closes[i-1])-1)
	}
	return out
}

func w2etfAssertInverseVolBuys(t *testing.T, d engine.DecisionRecord, closes map[string][]int64, lastClose map[string]int64) {
	t.Helper()
	inv, sum := make(map[string]float64), 0.0
	for sym, seq := range closes {
		inv[sym] = 1 / w2etfSampleStd(w2etfReturnsOf(seq[len(seq)-61:]))
		sum += inv[sym]
	}
	if len(d.Orders) != len(closes) {
		t.Fatalf("%d orders, want one buy for each of %d assets: %+v", len(d.Orders), len(closes), d.Orders)
	}
	for _, o := range d.Orders {
		unit := math.Ceil(float64(lastClose[o.Symbol]) * 1.015)
		got, want := float64(o.Qty.WholeInt())*unit/100_000_000*10_000, inv[o.Symbol]/sum*10_000
		if o.Side != ledger.SideBuy || math.Abs(got-want) > 3 {
			t.Fatalf("%s bought at %.1f bps (side %d), want %.1f from 60 traded returns of the signal month", o.Symbol, got, o.Side, want)
		}
	}
}

func TestW2ETFSplitInTheSignalMonthIsNotAReturn(t *testing.T) {
	t.Parallel()
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.November, 4), timeline.MakeDate(2025, time.January, 10))
	splitDay := timeline.MakeDate(2024, time.December, 16)
	split, losers := w2etfSectors[9], w2etfSectors[4:7]
	w := w2etfReversalStream(days, map[int][]string{202412: losers})
	w.facts = slices.DeleteFunc(w.facts, func(f timeline.Fact) bool { return f.Symbol == split })
	for _, d := range days {
		px := int64(10_000)
		if !d.Before(splitDay) {
			px = 2_000
		}
		w.addBar(split, d, px, px)
	}
	open := splitDay.KSTMarketOpenMicros()
	w.add(timeline.FactCorpAction, split, open, open, ledger.CorpAction{
		Date: splitDay, Symbol: split, Market: instrument.MarketKRXETF, Kind: ledger.CorpSplit, Num: 5, Den: 1, CashPerShare: wp9Px(2_000),
	})
	got := slices.Sorted(maps.Keys(w2etfHoldings(w2etfRun(t, "etf_sector_reversal_1m", w, 1000).FinalLedger)))
	if !slices.Equal(got, losers) {
		t.Fatalf("holding %v, want the three sectors that lost 10%% %v and not %s, whose 5:1 split returned zero", got, losers, split)
	}
}

func TestW2ETFVolatilityIgnoresQuotesOfZeroVolumeSessions(t *testing.T) {
	t.Parallel()
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.September, 2), timeline.MakeDate(2025, time.January, 3))
	signalDay, idleAsset := timeline.MakeDate(2024, time.December, 30), "132030"
	w := &w2etfStream{volume: 10_000_000}
	closes, last := make(map[string][]int64), make(map[string]int64)
	for i, sym := range w2etfMultiAsset {
		path, prev := w2etfWavePath(20+10*int64(i)), int64(10_000)
		for k, d := range days {
			if sym == idleAsset && k%9 == 4 {
				w.addIdleBar(sym, d, 13_000)
				continue
			}
			cur := path(k, d)
			w.addBar(sym, d, cur, prev)
			prev = cur
			if !d.After(signalDay) {
				closes[sym], last[sym] = append(closes[sym], cur), cur
			}
		}
	}
	w.addSeries(w2etfCash, days, w2etfFlat(100_000))
	res := w2etfRun(t, "etf_risk_parity_v2", w, 1000)
	if got := w2etfDecisionDates(res); len(got) == 0 || got[0] != signalDay.ISO() {
		t.Fatalf("decisions on %v, want the first on %s", got, signalDay.ISO())
	}
	w2etfAssertInverseVolBuys(t, res.Decisions[0], closes, last)
}

type w2etfLateMonthEnd struct {
	stream *w2etfStream
	closes map[string][]int64
	last   map[string]int64
}

func w2etfJanuary2003DecidedInFebruary(first timeline.Date, assets []string, jumper string) w2etfLateMonthEnd {
	days := slices.DeleteFunc(w2etfDaysBetween(first, timeline.MakeDate(2003, time.February, 14)), func(d timeline.Date) bool {
		return d.Int() == 20030131
	})
	out := w2etfLateMonthEnd{stream: &w2etfStream{volume: 10_000_000}, closes: make(map[string][]int64), last: make(map[string]int64)}
	for i, sym := range assets {
		path := w2etfWavePath(20 + 10*int64(i))
		if sym == jumper {
			quiet := path
			path = func(k int, d timeline.Date) int64 {
				if d.Int() >= 20030201 {
					return quiet(k, d) + 2_500
				}
				return quiet(k, d)
			}
		}
		out.stream.addSeries(sym, days, path)
		for k, d := range days {
			switch px := path(k, d); {
			case d.Int() < 20030201:
				out.closes[sym] = append(out.closes[sym], px)
			case d.Int() == 20030203:
				out.last[sym] = px
			}
		}
	}
	out.stream.addSeries(w2etfCash, days, w2etfFlat(100_000))
	return out
}

func TestW2ETFVolatilityOfAMonthDecidedLateExcludesTheNextMonth(t *testing.T) {
	t.Parallel()
	t.Run("etf_risk_parity_v2", func(t *testing.T) {
		assets := w2etfMultiAsset[:10]
		s := w2etfJanuary2003DecidedInFebruary(timeline.MakeDate(2002, time.October, 28), assets, assets[2])
		res := w2etfRun(t, "etf_risk_parity_v2", s.stream, 1000)
		if got := w2etfDecisionDates(res); len(got) == 0 || got[0] != "2003-02-03" {
			t.Fatalf("decisions on %v, want the January plan on 2003-02-03", got)
		}
		w2etfAssertInverseVolBuys(t, res.Decisions[0], s.closes, s.last)
	})
	t.Run("etf_sector_lowvol", func(t *testing.T) {
		s := w2etfJanuary2003DecidedInFebruary(timeline.MakeDate(2002, time.January, 21), w2etfSectors, w2etfSectors[0])
		res := w2etfRun(t, "etf_sector_lowvol", s.stream, 1000)
		if got := w2etfDecisionDates(res); len(got) == 0 || got[0] != "2003-02-03" {
			t.Fatalf("decisions on %v, want the January plan on 2003-02-03", got)
		}
		if got := slices.Sorted(maps.Keys(w2etfHoldings(res.FinalLedger))); !slices.Equal(got, w2etfSectors[:3]) {
			t.Fatalf("holding %v, want the quietest sectors through January %v although %s jumped in February", got, w2etfSectors[:3], w2etfSectors[0])
		}
	})
}

func TestW2ETFMonthWithoutAnEligibleAssetKeepsThePositions(t *testing.T) {
	t.Parallel()
	days := w2etfDaysBetween(timeline.MakeDate(2024, time.September, 2), timeline.MakeDate(2024, time.December, 27))
	w := &w2etfStream{volume: 10_000_000}
	for _, sym := range w2etfMultiAsset {
		for _, d := range days {
			if d.Month() == time.November {
				w.addIdleBar(sym, d, 10_000)
				continue
			}
			w.addBar(sym, d, 10_000, 10_000)
		}
	}
	w.addSeries(w2etfCash, days, w2etfFlat(100_000))
	res := w2etfRun(t, "etf_equal_weight", w, 1000)
	held := w2etfHoldingsAfter(res, timeline.MakeDate(2024, time.October, 31))
	w2etfAssertHoldings(t, "after the September plan", held, w2etfUniform(w2etfMultiAsset, 820))
	w2etfAssertHoldings(t, "after November without a traded asset", w2etfHoldings(res.FinalLedger), held)
	for _, d := range res.Decisions {
		if day := timeline.DateFromKSTMicros(d.DecisionTime.Micros()); !day.Before(timeline.MakeDate(2024, time.November, 29)) {
			t.Fatalf("%d orders on %s, want none until the December month-end", len(d.Orders), day.ISO())
		}
	}
}
