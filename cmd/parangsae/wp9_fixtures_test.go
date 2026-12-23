package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wp9Facts struct {
	seq   uint64
	facts []timeline.Fact
}

func wp9Px(v int64) fixed.Price {
	p, err := fixed.PriceFromInt(v)
	if err != nil {
		panic(err)
	}
	return p
}

func wp9Qty(v int64) fixed.Qty {
	q, err := fixed.QtyFromInt(v)
	if err != nil {
		panic(err)
	}
	return q
}

func wp9Sessions(first timeline.Date, n int) []timeline.Date {
	d := instrument.NextOrSameKRXTradingDay(first)
	out := make([]timeline.Date, 0, n)
	for len(out) < n {
		out = append(out, d)
		d = instrument.AddKRXTradingDays(d, 1)
	}
	return out
}

func (w *wp9Facts) add(kind timeline.FactKind, sym string, eventUs, availUs timeline.UtcMicros, payload any) {
	w.seq++
	w.facts = append(w.facts, timeline.Fact{
		TS: timeline.Timestamps{
			Event:     timeline.NewEventTs(eventUs),
			Available: timeline.NewAvailableTs(availUs),
			Received:  timeline.NewReceivedTs(availUs),
		},
		Seq:     w.seq,
		Symbol:  sym,
		Kind:    kind,
		Payload: payload,
	})
}

func (w *wp9Facts) bar(d timeline.Date, sym string, mkt instrument.Market, open, closePx, prevClose int64, verified bool) {
	w.sessionBar(d, sym, mkt, instrument.SessionRegular, open, closePx, prevClose, verified)
}

func (w *wp9Facts) sessionBar(d timeline.Date, sym string, mkt instrument.Market, session instrument.Session, open, closePx, prevClose int64, verified bool) {
	us := d.KSTMarketCloseMicros()
	w.add(timeline.FactBar, sym, us, us, pit.MarketBar{
		Date: d, Symbol: sym, Market: mkt, Session: session,
		RawOpen: wp9Px(open), RawHigh: wp9Px(max(open, closePx, prevClose)), RawLow: wp9Px(min(open, closePx, prevClose)),
		RawClose: wp9Px(closePx), PrevClose: wp9Px(prevClose),
		Volume: wp9Qty(1_000_000), VerifiedRaw: verified,
	})
}

func (w *wp9Facts) flatBars(dates []timeline.Date, sym string, mkt instrument.Market, px int64) {
	for _, d := range dates {
		w.bar(d, sym, mkt, px, px, px, true)
	}
}

func (w *wp9Facts) disclosure(availUs timeline.UtcMicros, sym, rcept, supersedes string, payload any) {
	w.add(timeline.FactDisclosure, sym, availUs, availUs, pit.DisclosureRecord{
		RceptNo: rcept, Supersedes: supersedes, StockCode: sym, ReportName: "wp9",
		EventTs: timeline.NewEventTs(availUs), AvailableTs: timeline.NewAvailableTs(availUs),
		Payload: payload,
	})
}

func (w *wp9Facts) cashDividend(exDate timeline.Date, sym string, mkt instrument.Market, perShare int64) {
	us := exDate.KSTMarketOpenMicros()
	w.add(timeline.FactCorpAction, sym, us, us, ledger.CorpAction{
		Date: exDate, Symbol: sym, Market: mkt,
		Kind: ledger.CorpCashDividend, CashPerShare: wp9Px(perShare),
	})
}

func (w *wp9Facts) series(d timeline.Date, availUs timeline.UtcMicros, name string, unit pit.MetricUnit, value int64, scaleExp int8) {
	w.add(timeline.FactSeries, "", availUs, availUs, pit.SeriesRecord{
		Date: d, Series: name, Unit: unit, Value: value, ScaleExp: scaleExp,
		RevisionID: "eod", AvailableTs: timeline.NewAvailableTs(availUs),
	})
}

func (w *wp9Facts) stream(t *testing.T) *timeline.Stream {
	t.Helper()
	st, err := timeline.NewStream(w.facts)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func wp9CourtConfig(mkt instrument.Market) engine.RunConfig {
	cash, err := fixed.CashFromInt(100_000_000)
	if err != nil {
		panic(err)
	}
	return engine.RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     cash,
		Costs:           instrument.DefaultKRXSchedule(mkt),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2027, time.January, 1),
	}
}

func wp9FillDates(res *engine.RunResult, sym string, side ledger.Side) []timeline.Date {
	var out []timeline.Date
	for _, f := range res.Fills {
		if f.Symbol == sym && f.Side == side {
			out = append(out, f.Date)
		}
	}
	return out
}

func wp9ISO(dates []timeline.Date) []string {
	out := make([]string, len(dates))
	for i, d := range dates {
		out[i] = d.ISO()
	}
	return out
}
