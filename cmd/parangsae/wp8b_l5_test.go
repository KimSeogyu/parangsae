package main

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP8bL5RightsFilingReevaluatedEachSessionUntilExRightsDate(t *testing.T) {
	t.Parallel()
	exRights := timeline.MakeDate(2026, time.December, 21)
	filed := instrument.AddKRXTradingDays(exRights, -10)
	const sym = "247540"

	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bProductionSessionWindows
	v.setSpot(sym, 50_000)
	item := v.addFiling(t, wp8bFiling{sym: sym, corpCode: "01133217", corpName: "에코프로비엠", filed: filed, seq: 10, reportNm: "주요사항보고서(유상증자결정)", xml: wp8bRightsXML(exRights)})
	v.setDartByRange([]opendart.ListItem{item})

	c := newWP8bStrategyRunner(t, v, f, "kr_rights_exrights_v1", rights.Parser{}, []string{"B001"})
	if err := c.poll(wp8bKST(filed, 10, 0, 0)); err != nil {
		t.Fatalf("filing-day poll: %v", err)
	}
	if got := len(v.buyPosts()); got != 0 {
		t.Fatalf("rights filing must not be entered before its ex-rights date, got %d entries", got)
	}
	if err := c.wal.Close(); err != nil {
		t.Fatal(err)
	}

	c = newWP8bStrategyRunner(t, v, f, "kr_rights_exrights_v1", rights.Parser{}, []string{"B001"})
	for _, d := range []timeline.Date{instrument.AddKRXTradingDays(exRights, -3), instrument.AddKRXTradingDays(exRights, -1)} {
		if err := c.poll(wp8bKST(d, 10, 0, 0)); err != nil {
			t.Fatalf("%s session poll: %v", d.ISO(), err)
		}
		if got := len(v.buyPosts()); got != 0 {
			t.Fatalf("%s: rights filing entered %d time(s) before the ex-rights date", d.ISO(), got)
		}
	}
	if err := c.poll(wp8bKST(exRights, 9, 0, 30)); err != nil {
		t.Fatalf("ex-rights session poll: %v", err)
	}
	live := wp8bLiveEntryOrders(t, c.wal)
	if len(live) != 1 || live[0].sym != sym || live[0].rcept != item.RceptNo || live[0].session != exRights {
		t.Fatalf("rights filing made ten sessions before the ex-rights date must be entered once on %s, got %v", exRights.ISO(), wp8bSortOrders(live))
	}
	if err := c.poll(wp8bKST(instrument.AddKRXTradingDays(exRights, 1), 10, 0, 0)); err != nil {
		t.Fatalf("post ex-rights poll: %v", err)
	}
	if got := len(v.buyPosts()); got != 1 {
		t.Fatalf("rights filing must not be re-entered after its ex-rights date, got %d entries", got)
	}

	var facts []timeline.Fact
	seq := uint64(1)
	for d := instrument.AddKRXTradingDays(filed, -1); !d.After(instrument.AddKRXTradingDays(exRights, 7)); d = instrument.AddKRXTradingDays(d, 1) {
		facts = append(facts, mkCLIBarFact(seq, d, sym, instrument.MarketKRXKOSPI, 50_000, 50_000, 50_000, 50_000, 50_000))
		seq++
	}
	facts = append(facts, wp8bCourtDisclosureFact(t, seq, item, v.zipBytes(item.RceptNo), rights.Parser{}, ""))
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	rec := &wp8bCourtRecorder{inner: &rightsExchangeStrat{}}
	cash, _ := fixed.CashFromInt(50_000_000)
	if _, err := engine.Run(stream, rec, engine.RunConfig{Mode: execution.ModeBacktest, InitialCash: cash, Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1}); err != nil {
		t.Fatal(err)
	}
	var courtEntries []wp8bSessionOrder
	for _, o := range rec.orders {
		if o.req.Side == ledger.SideBuy {
			courtEntries = append(courtEntries, wp8bSessionOrder{sym: o.req.Symbol, side: o.req.Side, rcept: wp8bRceptFromCID(o.req.ClientOrderID), session: o.date, qty: o.req.Qty.WholeInt()})
		}
	}
	if len(courtEntries) != 1 || courtEntries[0].session != live[0].session || courtEntries[0].rcept != live[0].rcept || courtEntries[0].qty != live[0].qty {
		t.Fatalf("court rights decision session must match the live entry session: court=%v live=%v", wp8bSortOrders(courtEntries), wp8bSortOrders(live))
	}
}

func TestWP8bL5RightsLiveDefaultsToB001DetailType(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	rc, out := f.run(t, append(f.args(v), "--strategy=rights"))
	if rc != 0 {
		t.Fatalf("live --strategy=rights --once exit %d\n%s", rc, out)
	}
	queries := v.listQueries()
	if len(queries) == 0 {
		t.Fatal("rights runner never listed OpenDART filings")
	}
	for _, q := range queries {
		if q.detailTy != "B001" {
			t.Fatalf("rights runner must poll B001 major-issue reports by default, queried pblntf_detail_ty=%q", q.detailTy)
		}
	}
	v2, f2 := wp8bSetupLive(t, 50_000_000)
	if rc, out := f2.run(t, f2.args(v2)); rc != 0 {
		t.Fatalf("live --strategy=tender --once exit %d\n%s", rc, out)
	}
	for _, q := range v2.listQueries() {
		if q.detailTy != "D004" {
			t.Fatalf("tender runner must keep polling D004 tender filings by default, queried %q", q.detailTy)
		}
	}
	v3, f3 := wp8bSetupLive(t, 50_000_000)
	if rc, out := f3.run(t, append(f3.args(v3), "--strategy=rights", "--detail-ty=")); rc != 0 {
		t.Fatalf("live --strategy=rights --detail-ty= --once exit %d\n%s", rc, out)
	}
	for _, q := range v3.listQueries() {
		if q.detailTy != "" {
			t.Fatalf("an explicit empty --detail-ty must list every detail type, queried %q", q.detailTy)
		}
	}
}
