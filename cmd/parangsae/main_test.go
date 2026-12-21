package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"parangsae/internal/court"
	"parangsae/internal/engine"
	"parangsae/internal/event"
	"parangsae/internal/event/rights"
	"parangsae/internal/event/tender"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

func TestRunDispatchRejectsUnknownSubcommand(t *testing.T) {
	if rc := run(nil); rc != 2 {
		t.Fatalf("empty args: got %d want 2", rc)
	}
	if rc := run([]string{"unknown"}); rc != 2 {
		t.Fatalf("unknown cmd: got %d want 2", rc)
	}
	if rc := run([]string{"help"}); rc != 0 {
		t.Fatalf("help cmd: got %d want 0", rc)
	}
}

func TestRunLiveRejectsModeLiveFailClosed(t *testing.T) {
	rc := run([]string{
		"live",
		"--mode=live",
		"--confirm-live",
		"--max-order-krw=5000000",
		"--max-daily-loss-krw=500000",
		"--strategy=kr_tender_exchange_v1",
	})
	if rc != 2 {
		t.Fatalf("expected ModeLive without verified receipt to fail closed with exit code 2, got %d", rc)
	}
}

func TestBuildCredReportRedactsSecretsAndWarnsOnWideMode(t *testing.T) {
	dir := t.TempDir()
	widePath := filepath.Join(dir, "wide.env")
	strictPath := filepath.Join(dir, "secrets.env")
	if err := os.WriteFile(widePath, []byte("KIS_LIVE_APP_KEY=wide-ignored-secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(widePath, 0o644); err != nil {
		t.Fatal(err)
	}
	content := strings.Join([]string{
		"DART_API_KEY=dart-super-secret",
		"KIS_PAPER_APP_KEY=kis-paper-secret",
	}, "\n")
	if err := os.WriteFile(strictPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(strictPath, 0o600); err != nil {
		t.Fatal(err)
	}
	store := secrets.LoadFrom([]string{widePath, strictPath}, func(string) string { return "" })
	report := buildCredReport(store)

	if len(report.LoadedFiles) != 1 || report.LoadedFiles[0] != strictPath {
		t.Fatalf("unexpected LoadedFiles: %v", report.LoadedFiles)
	}
	if len(report.PermissionWarnings) != 1 || !strings.Contains(report.PermissionWarnings[0], "0644") {
		t.Fatalf("unexpected PermissionWarnings: %v", report.PermissionWarnings)
	}
	if len(report.OpenDART) != 1 || !report.OpenDART[0].Present || report.OpenDART[0].MatchedName != "DART_API_KEY" {
		t.Fatalf("unexpected OpenDART status: %+v", report.OpenDART)
	}
	if len(report.KISPaper) != 3 || !report.KISPaper[0].Present || report.KISPaper[1].Present || report.KISPaper[2].Present {
		t.Fatalf("unexpected KISPaper status: %+v", report.KISPaper)
	}
	if len(report.KISLive) != 3 || report.KISLive[0].Present || report.KISLive[1].Present || report.KISLive[2].Present {
		t.Fatalf("unexpected KISLive status (0644 file must not load): %+v", report.KISLive)
	}

	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(raw)
	if strings.Contains(encoded, "dart-super-secret") || strings.Contains(encoded, "kis-paper-secret") || strings.Contains(encoded, "wide-ignored-secret") {
		t.Fatalf("cred report leaked secret value: %s", encoded)
	}
}

func mkCLIBarFact(seq uint64, dt timeline.Date, sym string, mkt instrument.Market, o, h, l, c, prev int64) timeline.Fact {
	po, _ := fixed.PriceFromInt(o)
	ph, _ := fixed.PriceFromInt(h)
	pl, _ := fixed.PriceFromInt(l)
	pc, _ := fixed.PriceFromInt(c)
	pp, _ := fixed.PriceFromInt(prev)
	vol, _ := fixed.QtyFromInt(100_000)
	ts := timeline.Timestamps{
		Event:     timeline.NewEventTs(dt.KSTMarketCloseMicros()),
		Available: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
	}
	return timeline.Fact{
		TS: ts, Seq: seq, Symbol: sym, Kind: timeline.FactBar,
		Payload: pit.MarketBar{
			Date: dt, Symbol: sym, Market: mkt,
			RawOpen: po, RawHigh: ph, RawLow: pl, RawClose: pc, PrevClose: pp, AdjClose: pc,
			Volume: vol, VerifiedRaw: true,
		},
	}
}

func snapshotRunResult(t *testing.T, res *engine.RunResult) []byte {
	t.Helper()
	type snap struct {
		CashTicks int64
		Decisions []engine.DecisionRecord
		Fills     []ledger.FillEvent
		Curve     []engine.EquityPoint
		Rejected  []engine.RejectedOrder
	}
	b, err := json.Marshal(snap{
		CashTicks: res.FinalLedger.Cash.Ticks(),
		Decisions: res.Decisions,
		Fills:     res.Fills,
		Curve:     res.EquityCurve,
		Rejected:  res.RejectedOrders,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBuiltInStrategiesMultiSymbol20IterationDeterminism(t *testing.T) {
	type symSpec struct {
		code string
		mkt  instrument.Market
	}
	syms := []symSpec{
		{code: "005930", mkt: instrument.MarketKRXKOSPI},
		{code: "000660", mkt: instrument.MarketKRXKOSPI},
		{code: "035420", mkt: instrument.MarketKRXKOSPI},
		{code: "247540", mkt: instrument.MarketKRXKOSDAQ},
		{code: "086520", mkt: instrument.MarketKRXKOSDAQ},
		{code: "068270", mkt: instrument.MarketKRXKOSPI},
		{code: "091990", mkt: instrument.MarketKRXKOSDAQ},
	}
	mktBySym := make(map[string]instrument.Market, len(syms))
	for _, s := range syms {
		mktBySym[s.code] = s.mkt
	}

	var dates []timeline.Date
	cur := timeline.MakeDate(2024, time.May, 2)
	for len(dates) < 10 {
		if instrument.IsKRXTradingDay(cur) {
			dates = append(dates, cur)
		}
		cur = cur.AddDays(1)
	}

	var tenderFacts []timeline.Fact
	var rightsFacts []timeline.Fact
	seqT := uint64(1)
	seqR := uint64(1)
	for dayIdx, dt := range dates {
		px := int64(10_000)
		if dayIdx >= 3 {
			px = 11_500
		}
		for _, s := range syms {
			tenderFacts = append(tenderFacts, mkCLIBarFact(seqT, dt, s.code, s.mkt, px, px, px, px, 10_000))
			seqT++
			rightsFacts = append(rightsFacts, mkCLIBarFact(seqR, dt, s.code, s.mkt, px, px, px, px, 10_000))
			seqR++
		}
		if dayIdx == 0 {
			ts := timeline.Timestamps{
				Event:     timeline.NewEventTs(dt.KSTMarketCloseMicros()),
				Available: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
			}
			offerPx, _ := fixed.PriceFromInt(12_500)
			for idx, s := range syms {
				rceptT := fmt.Sprintf("202405020000%02d", idx+1)
				tenderFacts = append(tenderFacts, timeline.Fact{
					TS: ts, Seq: seqT, Symbol: s.code, Kind: timeline.FactDisclosure,
					Payload: pit.DisclosureRecord{
						RceptNo: rceptT, StockCode: s.code, EventTs: ts.Event, AvailableTs: ts.Available,
						Payload: tender.OfferDoc{
							RceptNo:    rceptT,
							RceptDate:  dt,
							StockCode:  s.code,
							IsCash:     true,
							OfferPrice: offerPx,
							Condition:  tender.ConditionUnconditionalFull,
							StartDate:  dt,
							EndDate:    dates[8],
						},
					},
				})
				seqT++

				rceptR := fmt.Sprintf("202405020001%02d", idx+1)
				rightsFacts = append(rightsFacts, timeline.Fact{
					TS: ts, Seq: seqR, Symbol: s.code, Kind: timeline.FactDisclosure,
					Payload: pit.DisclosureRecord{
						RceptNo: rceptR, StockCode: s.code, EventTs: ts.Event, AvailableTs: ts.Available,
						Payload: rights.RightsOfferingDoc{
							RceptNo:      rceptR,
							RceptDate:    dt,
							StockCode:    s.code,
							Method:       rights.MethodShareholderAllotment,
							ExRightsDate: dt,
						},
					},
				})
				seqR++
			}
		}
	}

	tenderStream, err := timeline.NewStream(tenderFacts)
	if err != nil {
		t.Fatal(err)
	}
	rightsStream, err := timeline.NewStream(rightsFacts)
	if err != nil {
		t.Fatal(err)
	}

	initCash, _ := fixed.CashFromInt(50_000_000)
	cfg := engine.RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
	}

	checkDeterminism := func(label string, stream *timeline.Stream, factory func() engine.Strategy) {
		t.Helper()
		var baseline []byte
		for iter := 0; iter < 20; iter++ {
			res, err := engine.Run(stream, factory(), cfg)
			if err != nil {
				t.Fatalf("%s iter %d failed: %v", label, iter, err)
			}
			if len(res.RejectedOrders) != 0 {
				t.Fatalf("%s iter %d had unexpected rejected orders (cash oversubscription): %+v", label, iter, res.RejectedOrders)
			}
			if len(res.Fills) != 2*len(syms) {
				t.Fatalf("%s iter %d expected %d fills, got %d", label, iter, 2*len(syms), len(res.Fills))
			}
			if len(res.FinalLedger.Positions) != 0 {
				t.Fatalf("%s iter %d left open positions: %+v", label, iter, res.FinalLedger.Positions)
			}
			for _, dec := range res.Decisions {
				for _, ord := range dec.Orders {
					if wantMkt := mktBySym[ord.Symbol]; ord.Market != wantMkt {
						t.Fatalf("%s iter %d symbol %s order market=%v want %v", label, iter, ord.Symbol, ord.Market, wantMkt)
					}
				}
			}
			curSnap := snapshotRunResult(t, res)
			if iter == 0 {
				baseline = curSnap
			} else if !bytes.Equal(baseline, curSnap) {
				t.Fatalf("%s iter %d diverged from iteration 0", label, iter)
			}
		}
	}

	checkDeterminism("tenderExchangeStrat", tenderStream, func() engine.Strategy {
		return &tenderExchangeStrat{minDiscountBps: 100}
	})
	checkDeterminism("rightsExchangeStrat", rightsStream, func() engine.Strategy {
		return &rightsExchangeStrat{}
	})
}

func TestBuiltInStrategiesLimitLockRejectionRecovery(t *testing.T) {
	initCash, _ := fixed.CashFromInt(20_000_000)
	cfg := engine.RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
	}

	t.Run("tender_recovers_from_entry_limit_up_and_exit_limit_down", func(t *testing.T) {
		var dates []timeline.Date
		cur := timeline.MakeDate(2024, time.June, 3)
		for len(dates) < 10 {
			if instrument.IsKRXTradingDay(cur) {
				dates = append(dates, cur)
			}
			cur = cur.AddDays(1)
		}

		var facts []timeline.Fact
		seq := uint64(1)
		bars := []struct {
			px   int64
			prev int64
		}{
			{10_000, 10_000},
			{13_000, 10_000},
			{13_000, 13_000},
			{15_000, 13_000},
			{18_000, 15_000},
			{18_000, 18_000},
			{12_600, 18_000},
			{14_000, 12_600},
			{14_000, 14_000},
			{14_000, 14_000},
		}
		for i, b := range bars {
			facts = append(facts, mkCLIBarFact(seq, dates[i], "247540", instrument.MarketKRXKOSDAQ, b.px, b.px, b.px, b.px, b.prev))
			seq++
		}
		ts0 := timeline.Timestamps{
			Event:     timeline.NewEventTs(dates[0].KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(dates[0].KSTMarketCloseMicros()),
		}
		offerPx, _ := fixed.PriceFromInt(20_000)
		facts = append(facts, timeline.Fact{
			TS: ts0, Seq: seq, Symbol: "247540", Kind: timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{
				RceptNo: "20240603000001", StockCode: "247540", EventTs: ts0.Event, AvailableTs: ts0.Available,
				Payload: tender.OfferDoc{
					RceptNo:    "20240603000001",
					RceptDate:  dates[0],
					StockCode:  "247540",
					IsCash:     true,
					OfferPrice: offerPx,
					Condition:  tender.ConditionUnconditionalFull,
					StartDate:  dates[0],
					EndDate:    dates[8],
				},
			},
		})
		stream, err := timeline.NewStream(facts)
		if err != nil {
			t.Fatal(err)
		}
		res, err := engine.Run(stream, &tenderExchangeStrat{minDiscountBps: 100}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		sawLimitUp := false
		sawLimitDown := false
		for _, r := range res.RejectedOrders {
			if r.Reason == "limit_up_lock" {
				sawLimitUp = true
			}
			if r.Reason == "limit_down_lock" {
				sawLimitDown = true
			}
		}
		if !sawLimitUp || !sawLimitDown {
			t.Fatalf("expected both limit_up_lock and limit_down_lock rejections, got %+v", res.RejectedOrders)
		}
		if len(res.Fills) != 2 {
			t.Fatalf("expected 2 fills (retried entry + retried exit), got %d: %+v", len(res.Fills), res.Fills)
		}
		if len(res.FinalLedger.Positions) != 0 {
			t.Fatalf("expected 0 zombie positions after limit-down exit retry, got %+v", res.FinalLedger.Positions)
		}
	})

	t.Run("rights_rejected_buy_does_not_blacklist_and_exit_limit_down_recovers", func(t *testing.T) {
		var dates []timeline.Date
		cur := timeline.MakeDate(2024, time.July, 1)
		for len(dates) < 13 {
			if instrument.IsKRXTradingDay(cur) {
				dates = append(dates, cur)
			}
			cur = cur.AddDays(1)
		}

		var facts []timeline.Fact
		seq := uint64(1)
		bars := []struct {
			px   int64
			prev int64
		}{
			{10_000, 10_000},
			{13_000, 10_000},
			{13_000, 13_000},
			{13_000, 13_000},
			{13_000, 13_000},
			{14_000, 13_000},
			{15_000, 14_000},
			{15_000, 15_000},
			{15_000, 15_000},
			{15_000, 15_000},
			{10_500, 15_000},
			{12_000, 10_500},
			{12_000, 12_000},
		}
		for i, b := range bars {
			facts = append(facts, mkCLIBarFact(seq, dates[i], "005930", instrument.MarketKRXKOSPI, b.px, b.px, b.px, b.px, b.prev))
			seq++
		}
		mkRights := func(d timeline.Date, rcept string) {
			ts := timeline.Timestamps{
				Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
				Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
			}
			facts = append(facts, timeline.Fact{
				TS: ts, Seq: seq, Symbol: "005930", Kind: timeline.FactDisclosure,
				Payload: pit.DisclosureRecord{
					RceptNo: rcept, StockCode: "005930", EventTs: ts.Event, AvailableTs: ts.Available,
					Payload: rights.RightsOfferingDoc{
						RceptNo:      rcept,
						RceptDate:    d,
						StockCode:    "005930",
						Method:       rights.MethodShareholderAllotment,
						ExRightsDate: d,
					},
				},
			})
			seq++
		}
		mkRights(dates[0], "20240701000001")
		mkRights(dates[4], "20240705000001")

		stream, err := timeline.NewStream(facts)
		if err != nil {
			t.Fatal(err)
		}
		res, err := engine.Run(stream, &rightsExchangeStrat{}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		sawLimitUp := false
		sawLimitDown := false
		for _, r := range res.RejectedOrders {
			if r.Reason == "limit_up_lock" {
				sawLimitUp = true
			}
			if r.Reason == "limit_down_lock" {
				sawLimitDown = true
			}
		}
		if !sawLimitUp || !sawLimitDown {
			t.Fatalf("expected both limit_up_lock and limit_down_lock rejections, got %+v", res.RejectedOrders)
		}
		if len(res.Fills) != 2 {
			t.Fatalf("expected 2 fills on second rights event after first rejected buy, got %d", len(res.Fills))
		}
		if len(res.FinalLedger.Positions) != 0 {
			t.Fatalf("expected 0 zombie positions after limit-down exit retry, got %+v", res.FinalLedger.Positions)
		}
	})
}

func TestRightsIgnoresWithdrawnPreferredAndTenderExitsOnCancelledResult(t *testing.T) {
	initCash, _ := fixed.CashFromInt(50_000_000)
	cfg := engine.RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
	}

	var dates []timeline.Date
	cur := timeline.MakeDate(2024, time.August, 1)
	for len(dates) < 12 {
		if instrument.IsKRXTradingDay(cur) {
			dates = append(dates, cur)
		}
		cur = cur.AddDays(1)
	}

	t.Run("rights_skips_withdrawn_and_preferred", func(t *testing.T) {
		var facts []timeline.Fact
		seq := uint64(1)
		for _, dt := range dates[:8] {
			facts = append(facts, mkCLIBarFact(seq, dt, "005930", instrument.MarketKRXKOSPI, 10_000, 10_500, 9_900, 10_000, 10_000))
			seq++
			facts = append(facts, mkCLIBarFact(seq, dt, "000660", instrument.MarketKRXKOSPI, 10_000, 10_500, 9_900, 10_000, 10_000))
			seq++
			facts = append(facts, mkCLIBarFact(seq, dt, "035420", instrument.MarketKRXKOSPI, 10_000, 10_500, 9_900, 10_000, 10_000))
			seq++
		}
		ts0 := timeline.Timestamps{
			Event:     timeline.NewEventTs(dates[0].KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(dates[0].KSTMarketCloseMicros()),
		}
		facts = append(facts,
			timeline.Fact{
				TS: ts0, Seq: seq, Symbol: "005930", Kind: timeline.FactDisclosure,
				Payload: pit.DisclosureRecord{
					RceptNo: "20240801000001", StockCode: "005930", EventTs: ts0.Event, AvailableTs: ts0.Available,
					Payload: rights.RightsOfferingDoc{
						RceptNo: "20240801000001", RceptDate: dates[0], StockCode: "005930",
						Method: rights.MethodShareholderAllotment, ExRightsDate: dates[0], IsWithdrawn: true,
					},
				},
			},
			timeline.Fact{
				TS: ts0, Seq: seq + 1, Symbol: "000660", Kind: timeline.FactDisclosure,
				Payload: pit.DisclosureRecord{
					RceptNo: "20240801000002", StockCode: "000660", EventTs: ts0.Event, AvailableTs: ts0.Available,
					Payload: rights.RightsOfferingDoc{
						RceptNo: "20240801000002", RceptDate: dates[0], StockCode: "000660",
						Method: rights.MethodShareholderAllotment, ExRightsDate: dates[0], IsPreferred: true,
					},
				},
			},
			timeline.Fact{
				TS: ts0, Seq: seq + 2, Symbol: "035420", Kind: timeline.FactDisclosure,
				Payload: pit.DisclosureRecord{
					RceptNo: "20240801000003", StockCode: "035420", EventTs: ts0.Event, AvailableTs: ts0.Available,
					Payload: rights.RightsOfferingDoc{
						RceptNo: "20240801000003", RceptDate: dates[0], StockCode: "035420",
						Method: rights.MethodShareholderAllotment, ExRightsDate: dates[0],
					},
				},
			},
		)
		stream, err := timeline.NewStream(facts)
		if err != nil {
			t.Fatal(err)
		}
		res, err := engine.Run(stream, &rightsExchangeStrat{}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Fills) != 2 {
			t.Fatalf("expected 2 fills (only 035420 traded), got %d: %+v", len(res.Fills), res.Fills)
		}
		for _, f := range res.Fills {
			if f.Symbol != "035420" {
				t.Fatalf("expected only 035420 to trade, got fill on %s", f.Symbol)
			}
		}
	})

	t.Run("tender_exits_immediately_on_cancelled_result_doc", func(t *testing.T) {
		var facts []timeline.Fact
		seq := uint64(1)
		for _, dt := range dates[:10] {
			facts = append(facts, mkCLIBarFact(seq, dt, "005930", instrument.MarketKRXKOSPI, 10_000, 10_200, 9_800, 10_000, 10_000))
			seq++
		}
		eod0 := dates[0].KSTMarketOpenMicros() + eod1800OffsetMicros
		ts0 := timeline.Timestamps{Event: timeline.NewEventTs(eod0), Available: timeline.NewAvailableTs(eod0)}
		offerPx, _ := fixed.PriceFromInt(13_000)
		facts = append(facts, timeline.Fact{
			TS: ts0, Seq: seq, Symbol: "005930", Kind: timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{
				RceptNo: "20240801000010", StockCode: "005930", EventTs: ts0.Event, AvailableTs: ts0.Available,
				Payload: tender.OfferDoc{
					RceptNo: "20240801000010", RceptDate: dates[0], StockCode: "005930",
					IsCash: true, OfferPrice: offerPx, Condition: tender.ConditionUnconditionalFull,
					StartDate: dates[0], EndDate: dates[9],
				},
			},
		})
		seq++

		eod2 := dates[2].KSTMarketOpenMicros() + eod1800OffsetMicros
		ts2 := timeline.Timestamps{Event: timeline.NewEventTs(eod2), Available: timeline.NewAvailableTs(eod2)}
		facts = append(facts, timeline.Fact{
			TS: ts2, Seq: seq, Symbol: "005930", Kind: timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{
				RceptNo: "20240805000011", Supersedes: "20240801000010", StockCode: "005930",
				EventTs: ts2.Event, AvailableTs: ts2.Available,
				Payload: tender.ResultDoc{
					RceptNo: "20240805000011", RceptDate: dates[2], StockCode: "005930",
					WasCancelled: true,
				},
			},
		})

		stream, err := timeline.NewStream(facts)
		if err != nil {
			t.Fatal(err)
		}
		res, err := engine.Run(stream, &tenderExchangeStrat{minDiscountBps: 100}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Fills) != 2 {
			t.Fatalf("expected 2 fills (entry on dates[1], cancel-exit on dates[3]), got %d: %+v", len(res.Fills), res.Fills)
		}
		if res.Fills[0].Date != dates[1] || res.Fills[0].Side != ledger.SideBuy {
			t.Fatalf("unexpected entry fill: %+v", res.Fills[0])
		}
		if res.Fills[1].Date != dates[3] || res.Fills[1].Side != ledger.SideSell {
			t.Fatalf("expected immediate cancel exit on %s (well before scheduled exit %s), got %+v",
				dates[3].ISO(), dates[6].ISO(), res.Fills[1])
		}
		if len(res.Decisions) < 2 || len(res.Decisions[1].Orders) != 1 || !res.Decisions[1].Orders[0].ReduceOnly {
			t.Fatalf("expected ReduceOnly market sell on cancellation step, got %+v", res.Decisions)
		}
	})
}

func TestStreamJSONLCodecRoundTripAndOrdering(t *testing.T) {
	if _, err := FormatMarket(instrument.Market(99)); err == nil {
		t.Fatal("expected FormatMarket to reject unknown market")
	}
	if _, err := ParseMarket("KONEX"); err == nil {
		t.Fatal("expected ParseMarket to reject KONEX")
	}
	for _, m := range []instrument.Market{instrument.MarketKRXKOSPI, instrument.MarketKRXKOSDAQ, instrument.MarketUS} {
		s, err := FormatMarket(m)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParseMarket(s)
		if err != nil || got != m {
			t.Fatalf("market round-trip %v -> %q -> %v (err=%v)", m, s, got, err)
		}
	}

	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	px10k, _ := fixed.PriceFromInt(10_000)
	px11k, _ := fixed.PriceFromInt(11_000)
	px500, _ := fixed.PriceFromInt(500)
	px8k, _ := fixed.PriceFromInt(8_000)
	vol, _ := fixed.QtyFromInt(50_000)

	liveAvail := d1.KSTMarketOpenMicros() + 2*3600*1_000_000
	liveEvent := liveAvail - 5_000_000
	liveRecv := liveAvail + 1_000_000

	records := []StreamRecord{
		{
			Kind:   "disclosure",
			Date:   d2,
			Symbol: "005930",
			Market: "KRX_KOSPI",
			Disclosure: &StreamDisclosure{
				Family:     event.FamilyTender,
				RceptNo:    "20240503000002",
				Supersedes: "20240502000001",
				CorpCode:   "00126380",
				CorpName:   "삼성전자",
				ReportName: "공개매수철회신고서",
				PlainText:  "공개매수를 철회합니다. 최초 접수번호 20240502000001",
			},
		},
		{
			Kind:        "disclosure",
			Date:        d1,
			EventTs:     timeline.NewEventTs(liveEvent),
			AvailableTs: timeline.NewAvailableTs(liveAvail),
			ReceivedTs:  timeline.NewReceivedTs(liveRecv),
			Symbol:      "005930",
			Market:      "KRX_KOSPI",
			Disclosure: &StreamDisclosure{
				Family:     event.FamilyTender,
				RceptNo:    "20240502000001",
				CorpCode:   "00126380",
				CorpName:   "삼성전자",
				ReportName: "공개매수신고서",
				PlainText:  "현금 공개매수가격 12,500원 공개매수예정수량 50,000주 응모주식수 전부를 매수 공개매수기간 2024.05.02 ~ 2024.05.24",
				TimeSource: opendart.TimeSourceObservedLive,
			},
		},
		{
			Kind:   "disclosure",
			Date:   d1,
			Symbol: "247540",
			Market: "KRX_KOSDAQ",
			Disclosure: &StreamDisclosure{
				Family:     event.FamilyRights,
				RceptNo:    "20240502000005",
				CorpCode:   "01133217",
				CorpName:   "에코프로비엠",
				ReportName: "주요사항보고서(유상증자결정)",
				PlainText:  "신주의 종류와 수 보통주식 1,000,000주 증자방식 주주배정 후 실권주 일반공모 확정발행가액 8,000원 신주배정기준일 2024-05-10 1주당 신주배정주식수 0.25",
			},
		},
		{
			Kind:   "bar",
			Date:   d1,
			Symbol: "005930",
			Market: "KRX_KOSPI",
			Bar: &StreamBar{
				RawOpen: px10k, RawHigh: px11k, RawLow: px10k, RawClose: px10k,
				PrevClose: px10k, AdjClose: px10k, Volume: vol, VerifiedRaw: true,
			},
		},
		{
			Kind:   "corp_action",
			Date:   d1,
			Symbol: "005930",
			Market: "KRX_KOSPI",
			CorpAction: &StreamCorpAction{
				ActionKind: "SPLIT",
				Num:        2,
				Den:        1,
			},
		},
		{
			Kind:   "corp_action",
			Date:   d1,
			Symbol: "005930",
			Market: "KRX_KOSPI",
			CorpAction: &StreamCorpAction{
				ActionKind:   "CASH_DIVIDEND",
				CashPerShare: px500,
			},
		},
		{
			Kind:   "corp_action",
			Date:   d1,
			Symbol: "247540",
			Market: "KRX_KOSDAQ",
			CorpAction: &StreamCorpAction{
				ActionKind:        "RIGHTS_ENTITLEMENT",
				Num:               1,
				Den:               4,
				CashPerShare:      px8k,
				EntitlementSymbol: "247540.RT",
			},
		},
		{
			Kind:   "corp_action",
			Date:   d2,
			Symbol: "247540",
			Market: "KRX_KOSDAQ",
			CorpAction: &StreamCorpAction{
				ActionKind:        "RIGHTS_EXERCISE",
				Num:               1,
				Den:               1,
				CashPerShare:      px8k,
				EntitlementSymbol: "247540.RT",
			},
		},
		{
			Kind:   "corp_action",
			Date:   d2,
			Symbol: "005930",
			Market: "KRX_KOSPI",
			CorpAction: &StreamCorpAction{
				ActionKind: "DELIST",
			},
		},
	}

	streamPath := filepath.Join(t.TempDir(), "canonical.jsonl")
	if err := WriteStreamJSONL(streamPath, records); err != nil {
		t.Fatalf("WriteStreamJSONL failed: %v", err)
	}
	wantHash, err := forward.SHA256File(streamPath)
	if err != nil {
		t.Fatal(err)
	}
	stream, gotHash, err := LoadStreamJSONL(streamPath)
	if err != nil {
		t.Fatalf("LoadStreamJSONL failed: %v", err)
	}
	if gotHash != wantHash {
		t.Fatalf("sha256 mismatch: got %s want %s", gotHash, wantHash)
	}
	if stream.Len() != len(records) {
		t.Fatalf("stream len=%d want %d", stream.Len(), len(records))
	}

	lastAv, _ := stream.LastAvailable()
	facts := stream.CausalSlice(timeline.NewDecisionTime(lastAv.Micros()))
	if facts[0].Value().Kind != timeline.FactCorpAction || facts[1].Value().Kind != timeline.FactCorpAction || facts[2].Value().Kind != timeline.FactCorpAction {
		t.Fatalf("expected 09:00 KST corp_actions first on d1, got kinds: %v, %v, %v",
			facts[0].Value().Kind, facts[1].Value().Kind, facts[2].Value().Kind)
	}
	liveFact := facts[3].Value()
	if liveFact.Kind != timeline.FactDisclosure ||
		liveFact.TS.Event.Micros() != liveEvent ||
		liveFact.TS.Available.Micros() != liveAvail ||
		liveFact.TS.Received.Micros() != liveRecv {
		t.Fatalf("live disclosure timestamps not preserved: %+v", liveFact)
	}
	offerRec := liveFact.Payload.(pit.DisclosureRecord)
	if _, isOffer := offerRec.Payload.(tender.OfferDoc); !isOffer {
		t.Fatalf("expected tender.OfferDoc payload, got %T", offerRec.Payload)
	}
	lastDisc := facts[len(facts)-1].Value().Payload.(pit.DisclosureRecord)
	resDoc, isRes := lastDisc.Payload.(tender.ResultDoc)
	if !isRes || !resDoc.WasCancelled || lastDisc.Supersedes != "20240502000001" {
		t.Fatalf("expected cancelled ResultDoc preserving Supersedes, got %+v (%T)", lastDisc, lastDisc.Payload)
	}
}

func TestLoadStreamJSONLStrictRejectionWithLineErrors(t *testing.T) {
	validLine1 := `{"kind":"bar","date":"2024-05-02","event_ts":1714631400000000,"available_ts":1714631400000000,"received_ts":1714631400000000,"symbol":"005930","market":"KRX_KOSPI","bar":{"raw_open":"10000","raw_high":"10100","raw_low":"9900","raw_close":"10000","prev_close":"10000","adj_close":"10000","volume":"50000","is_halted":false,"is_delisted":false,"verified_raw":true}}`

	cases := []struct {
		name  string
		line2 string
	}{
		{
			name:  "unknown_json_field",
			line2: `{"kind":"bar","unknown_field":123,"date":"2024-05-03","event_ts":1714717800000000,"available_ts":1714717800000000,"received_ts":1714717800000000,"symbol":"005930","market":"KRX_KOSPI","bar":{"raw_open":"10000","raw_high":"10000","raw_low":"10000","raw_close":"10000","prev_close":"10000","adj_close":"10000","volume":"50000","is_halted":false,"is_delisted":false,"verified_raw":true}}`,
		},
		{
			name:  "negative_price",
			line2: `{"kind":"bar","date":"2024-05-03","event_ts":1714717800000000,"available_ts":1714717800000000,"received_ts":1714717800000000,"symbol":"005930","market":"KRX_KOSPI","bar":{"raw_open":"-10000","raw_high":"10000","raw_low":"10000","raw_close":"10000","prev_close":"10000","adj_close":"10000","volume":"50000","is_halted":false,"is_delisted":false,"verified_raw":true}}`,
		},
		{
			name:  "available_before_event",
			line2: `{"kind":"bar","date":"2024-05-03","event_ts":1714717800000000,"available_ts":1714717700000000,"received_ts":1714717800000000,"symbol":"005930","market":"KRX_KOSPI","bar":{"raw_open":"10000","raw_high":"10000","raw_low":"10000","raw_close":"10000","prev_close":"10000","adj_close":"10000","volume":"50000","is_halted":false,"is_delisted":false,"verified_raw":true}}`,
		},
		{
			name:  "received_before_available",
			line2: `{"kind":"bar","date":"2024-05-03","event_ts":1714717800000000,"available_ts":1714717800000000,"received_ts":1714717700000000,"symbol":"005930","market":"KRX_KOSPI","bar":{"raw_open":"10000","raw_high":"10000","raw_low":"10000","raw_close":"10000","prev_close":"10000","adj_close":"10000","volume":"50000","is_halted":false,"is_delisted":false,"verified_raw":true}}`,
		},
		{
			name:  "non_positive_event_ts",
			line2: `{"kind":"bar","date":"2024-05-03","event_ts":0,"available_ts":1714717800000000,"received_ts":1714717800000000,"symbol":"005930","market":"KRX_KOSPI","bar":{"raw_open":"10000","raw_high":"10000","raw_low":"10000","raw_close":"10000","prev_close":"10000","adj_close":"10000","volume":"50000","is_halted":false,"is_delisted":false,"verified_raw":true}}`,
		},
		{
			name:  "invalid_ohlc_bounds",
			line2: `{"kind":"bar","date":"2024-05-03","event_ts":1714717800000000,"available_ts":1714717800000000,"received_ts":1714717800000000,"symbol":"005930","market":"KRX_KOSPI","bar":{"raw_open":"10000","raw_high":"9500","raw_low":"10000","raw_close":"10000","prev_close":"10000","adj_close":"10000","volume":"50000","is_halted":false,"is_delisted":false,"verified_raw":true}}`,
		},
		{
			name:  "wrong_substruct_presence",
			line2: `{"kind":"bar","date":"2024-05-03","event_ts":1714717800000000,"available_ts":1714717800000000,"received_ts":1714717800000000,"symbol":"005930","market":"KRX_KOSPI","corp_action":{"action_kind":"DELIST"}}`,
		},
		{
			name:  "invalid_rcept_no",
			line2: `{"kind":"disclosure","date":"2024-05-03","event_ts":1714726800000000,"available_ts":1714726800000000,"received_ts":1714726800000000,"symbol":"005930","market":"KRX_KOSPI","disclosure":{"family":"tender","rcept_no":"NOT-14-DIGITS","report_name":"공개매수신고서","plain_text":"현금 매수가격 12,000원","time_source":"estimated_eod_1800_kst"}}`,
		},
		{
			name:  "unknown_disclosure_family",
			line2: `{"kind":"disclosure","date":"2024-05-03","event_ts":1714726800000000,"available_ts":1714726800000000,"received_ts":1714726800000000,"symbol":"005930","market":"KRX_KOSPI","disclosure":{"family":"buyback","rcept_no":"20240503000001","report_name":"자기주식취득결정","plain_text":"보통주 10,000주","time_source":"estimated_eod_1800_kst"}}`,
		},
		{
			name:  "malformed_disclosure_text",
			line2: `{"kind":"disclosure","date":"2024-05-03","event_ts":1714726800000000,"available_ts":1714726800000000,"received_ts":1714726800000000,"symbol":"005930","market":"KRX_KOSPI","disclosure":{"family":"tender","rcept_no":"20240503000001","report_name":"공개매수신고서","plain_text":"깨진 본문 아무 필드도 없음","time_source":"estimated_eod_1800_kst"}}`,
		},
		{
			name:  "invalid_corp_action_params",
			line2: `{"kind":"corp_action","date":"2024-05-03","event_ts":1714694400000000,"available_ts":1714694400000000,"received_ts":1714694400000000,"symbol":"005930","market":"KRX_KOSPI","corp_action":{"action_kind":"SPLIT","num":0,"den":1}}`,
		},
	}

	dir := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".jsonl")
			body := validLine1 + "\n" + tc.line2 + "\n"
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, err := LoadStreamJSONL(p)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !strings.Contains(err.Error(), "line 2:") {
				t.Fatalf("expected line 2 error prefix for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestReconcileSymbolTimelineThreeTiersAndDelist(t *testing.T) {
	d1 := timeline.MakeDate(2022, time.May, 2)
	d2 := timeline.MakeDate(2022, time.May, 3)
	d3 := timeline.MakeDate(2022, time.May, 4)

	t.Run("tier2_krx_raw_csv_korean_and_english_headers_and_tick_grid", func(t *testing.T) {
		dir := t.TempDir()
		korCSV := filepath.Join(dir, "247540.csv")
		korData := strings.Join([]string{
			"일자,시가,고가,저가,종가,거래량",
			`"2022/05/03","120,200","120,400","120,100","120,300","55,000"`,
			`"2022/05/02","120,100","120,200","120,000","120,100","40,000"`,
		}, "\n")
		if err := os.WriteFile(korCSV, []byte(korData), 0o600); err != nil {
			t.Fatal(err)
		}
		kosdaqBars, err := LoadKRXRawCSV(korCSV, "247540", instrument.MarketKRXKOSDAQ, d1, d3)
		if err != nil {
			t.Fatal(err)
		}
		if len(kosdaqBars) != 2 || !kosdaqBars[0].VerifiedRaw || !kosdaqBars[1].VerifiedRaw {
			t.Fatalf("expected 120,100 KRW pre-2023 KOSDAQ bars to be VerifiedRaw=true, got %+v", kosdaqBars)
		}
		kospiBars, err := LoadKRXRawCSV(korCSV, "247540", instrument.MarketKRXKOSPI, d1, d3)
		if err != nil {
			t.Fatal(err)
		}
		if kospiBars[0].VerifiedRaw || kospiBars[1].VerifiedRaw {
			t.Fatalf("expected 120,100 KRW pre-2023 under KOSPI 500-KRW tick grid to have VerifiedRaw=false, got %+v", kospiBars)
		}

		engCSV := filepath.Join(dir, "005930.csv")
		engData := strings.Join([]string{
			"date,open,high,low,close,volume",
			"2022-05-02,67000,67500,66800,67300,120000",
			"2022-05-03,67400,67800,67100,67500,115000",
		}, "\n")
		if err := os.WriteFile(engCSV, []byte(engData), 0o600); err != nil {
			t.Fatal(err)
		}
		engBars, err := LoadKRXRawCSV(engCSV, "005930", instrument.MarketKRXKOSPI, d1, d3)
		if err != nil {
			t.Fatal(err)
		}
		if len(engBars) != 2 || !engBars[0].VerifiedRaw || !engBars[1].VerifiedRaw {
			t.Fatalf("expected English header KRX CSV bars to be VerifiedRaw=true, got %+v", engBars)
		}
		if engBars[1].PrevClose != engBars[0].RawClose {
			t.Fatalf("expected PrevClose=%v want %v", engBars[1].PrevClose, engBars[0].RawClose)
		}
	})

	t.Run("tier3_fchart_reverse_split_reconstruction_honesty_gate", func(t *testing.T) {
		mkFChartBar := func(d timeline.Date, won int64) pit.MarketBar {
			px, _ := fixed.PriceFromInt(won)
			vol, _ := fixed.QtyFromInt(10_000)
			return pit.MarketBar{
				Date: d, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
				RawOpen: px, RawHigh: px, RawLow: px, RawClose: px, AdjClose: px, Volume: vol,
			}
		}
		fcBars := []pit.MarketBar{
			mkFChartBar(d1, 10_000),
			mkFChartBar(d2, 10_000),
			mkFChartBar(d3, 10_200),
		}
		splits := []opendart.CorpActionEvent{
			{
				RceptNo:       "20220415000001",
				RceptDate:     timeline.MakeDate(2022, time.April, 15),
				CorpCode:      "00126380",
				StockCode:     "005930",
				Kind:          opendart.ActionSplit,
				EffectiveDate: d3,
				Num:           50,
				Den:           1,
			},
		}

		barsOK, recsOK, err := ReconcileSymbolTimeline("005930", instrument.MarketKRXKOSPI, d1, d3, nil, nil, fcBars, splits, true, DelistInfo{})
		if err != nil {
			t.Fatal(err)
		}
		want500k, _ := fixed.PriceFromInt(500_000)
		want10200, _ := fixed.PriceFromInt(10_200)
		if len(barsOK) != 3 || barsOK[0].RawClose != want500k || barsOK[1].RawClose != want500k || barsOK[2].RawClose != want10200 {
			t.Fatalf("unexpected Tier 3 reconstructed prices: %+v", barsOK)
		}
		for _, b := range barsOK {
			if !b.VerifiedRaw {
				t.Fatalf("expected VerifiedRaw=true when dartActionsOK and 100%% on tick grid: %+v", b)
			}
		}
		if len(recsOK) != 1 || recsOK[0].CorpAction == nil || recsOK[0].CorpAction.ActionKind != "SPLIT" {
			t.Fatalf("expected 1 SPLIT StreamRecord, got %+v", recsOK)
		}

		barsNoDART, _, err := ReconcileSymbolTimeline("005930", instrument.MarketKRXKOSPI, d1, d3, nil, nil, fcBars, splits, false, DelistInfo{})
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range barsNoDART {
			if b.VerifiedRaw {
				t.Fatalf("expected VerifiedRaw=false when dartActionsOK=false: %+v", b)
			}
		}

		distorted := []pit.MarketBar{
			mkFChartBar(d1, 10_003),
			mkFChartBar(d2, 10_000),
			mkFChartBar(d3, 10_200),
		}
		barsOffGrid, _, err := ReconcileSymbolTimeline("005930", instrument.MarketKRXKOSPI, d1, d3, nil, nil, distorted, splits, true, DelistInfo{})
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range barsOffGrid {
			if b.VerifiedRaw {
				t.Fatalf("expected 100%% VerifiedRaw=false when any reconstructed bar misses tick grid: %+v", b)
			}
		}
	})
}

func buildCLITenderRecords(startYear, numCycles int) []StreamRecord {
	var records []StreamRecord
	cur := timeline.MakeDate(startYear, time.March, 4)
	cyclePrices := []int64{10_000, 10_000, 10_000, 11_800, 11_800, 11_800, 11_800}
	var dates []timeline.Date
	for len(dates) < numCycles*len(cyclePrices) {
		if instrument.IsKRXTradingDay(cur) {
			dates = append(dates, cur)
		}
		cur = cur.AddDays(1)
	}
	vol, _ := fixed.QtyFromInt(50_000)
	for c := 0; c < numCycles; c++ {
		sym := fmt.Sprintf("00%02d10", c+10)
		startIdx := c * len(cyclePrices)
		startDt := dates[startIdx]
		endDt := instrument.AddKRXTradingDays(startDt, 6)
		for k, px := range cyclePrices {
			d := dates[startIdx+k]
			prev := px
			if k > 0 {
				prev = cyclePrices[k-1]
			}
			pCur, _ := fixed.PriceFromInt(px)
			pPrev, _ := fixed.PriceFromInt(prev)
			records = append(records, StreamRecord{
				Kind:   "bar",
				Date:   d,
				Symbol: sym,
				Market: "KRX_KOSPI",
				Bar: &StreamBar{
					RawOpen:     pCur,
					RawHigh:     pCur,
					RawLow:      pCur,
					RawClose:    pCur,
					PrevClose:   pPrev,
					AdjClose:    pCur,
					Volume:      vol,
					VerifiedRaw: true,
				},
			})
			if k == 0 {
				records = append(records, StreamRecord{
					Kind:   "disclosure",
					Date:   d,
					Symbol: sym,
					Market: "KRX_KOSPI",
					Disclosure: &StreamDisclosure{
						Family:     event.FamilyTender,
						RceptNo:    fmt.Sprintf("%s%06d", d.Compact(), c+1),
						ReportName: "공개매수신고서",
						PlainText: fmt.Sprintf("현금 공개매수가격 12,500원 공개매수예정수량 50,000주 응모주식수 전부를 매수 공개매수기간 %s ~ %s",
							startDt.ISO(), endDt.ISO()),
					},
				})
			}
		}
	}
	return records
}

func TestRunCourtCLISingleShotUnlockHoldout(t *testing.T) {
	dir := t.TempDir()
	preregPath := filepath.Join(dir, "prereg.md")
	devPath := filepath.Join(dir, "dev_stream.jsonl")
	holdPath := filepath.Join(dir, "holdout_stream.jsonl")
	trialLogPath := filepath.Join(dir, "trials.jsonl")
	devReceiptPath := filepath.Join(dir, "dev_receipt.json")
	holdReceiptPath := filepath.Join(dir, "holdout_receipt.json")

	if err := os.WriteFile(preregPath, []byte("# Frozen Tender Preregistration v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteStreamJSONL(devPath, buildCLITenderRecords(2024, 5)); err != nil {
		t.Fatal(err)
	}
	if err := WriteStreamJSONL(holdPath, buildCLITenderRecords(2025, 3)); err != nil {
		t.Fatal(err)
	}

	if rc := run([]string{
		"court",
		"--strategy=tender",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--stream=" + devPath,
		"--unlock-holdout",
		"--trial-log=" + trialLogPath,
	}); rc != 2 {
		t.Fatalf("expected exit 2 when --unlock-holdout lacks --holdout-stream, got %d", rc)
	}

	if rc := run([]string{
		"court",
		"--strategy=tender",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--stream=" + devPath,
		"--trial-log=" + trialLogPath,
		"--receipt-out=" + devReceiptPath,
	}); rc != 1 {
		t.Fatalf("expected dev-only court run to exit 1 (holdout sealed), got %d", rc)
	}
	trials1, err := forward.ReadTrials(trialLogPath)
	if err != nil || len(trials1) != 1 || trials1[0].TrialSeq != 1 || trials1[0].HoldoutUnlocked {
		t.Fatalf("expected exactly 1 dev trial record (M=1), got %+v err=%v", trials1, err)
	}

	if rc := run([]string{
		"court",
		"--strategy=tender",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--stream=" + devPath,
		"--holdout-stream=" + holdPath,
		"--unlock-holdout",
		"--trial-log=" + trialLogPath,
		"--receipt-out=" + holdReceiptPath,
	}); rc != 0 {
		t.Fatalf("expected single-shot holdout unlock to exit 0 (PROVEN_VALID), got %d", rc)
	}
	trials2, err := forward.ReadTrials(trialLogPath)
	if err != nil || len(trials2) != 2 || trials2[1].TrialSeq != 2 || !trials2[1].HoldoutUnlocked {
		t.Fatalf("expected M to increment by 1 to 2 with HoldoutUnlocked=true, got %+v err=%v", trials2, err)
	}

	receiptRaw, err := os.ReadFile(holdReceiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var receipt court.Verdict
	if err := json.Unmarshal(receiptRaw, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Status != court.StatusProvenValid || receipt.StrategyName != "kr_tender_exchange_v1" || receipt.CumulativeTrialsM != 2 || receipt.Holdout == nil || !receipt.Holdout.Evaluated {
		t.Fatalf("unexpected holdout receipt: %+v", receipt)
	}

	if rc := run([]string{
		"court",
		"--strategy=tender",
		"--hypothesis=H_CLI_TENDER",
		"--prereg=" + preregPath,
		"--stream=" + devPath,
		"--holdout-stream=" + holdPath,
		"--unlock-holdout",
		"--trial-log=" + trialLogPath,
	}); rc != 1 {
		t.Fatalf("expected second --unlock-holdout CLI call to fail with exit 1, got %d", rc)
	}
	trials3, err := forward.ReadTrials(trialLogPath)
	if err != nil || len(trials3) != 2 {
		t.Fatalf("rejected second holdout attempt must not append a 3rd trial: %+v err=%v", trials3, err)
	}
}

func makeMockZipXML(t *testing.T, xmlContent string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("document.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(xmlContent)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCollectToCourtEndToEndPipelineSurvivorshipAndCacheSafety(t *testing.T) {
	var dates2022 []timeline.Date
	cur := timeline.MakeDate(2022, time.May, 2)
	for len(dates2022) < 35 {
		if instrument.IsKRXTradingDay(cur) {
			dates2022 = append(dates2022, cur)
		}
		cur = cur.AddDays(1)
	}
	from2022 := dates2022[0]
	to2022 := dates2022[len(dates2022)-1]

	var dates2025 []timeline.Date
	cur25 := timeline.MakeDate(2025, time.March, 4)
	for len(dates2025) < 21 {
		if instrument.IsKRXTradingDay(cur25) {
			dates2025 = append(dates2025, cur25)
		}
		cur25 = cur25.AddDays(1)
	}
	from2025 := dates2025[0]
	to2025 := dates2025[len(dates2025)-1]

	type mockDoc struct {
		item opendart.ListItem
		xml  string
	}
	mkTenderXML := func(offerWon int64, startDt, endDt timeline.Date) string {
		return fmt.Sprintf("<DOCUMENT><P>현금 공개매수가격 %d원 공개매수예정수량 100,000주 응모주식수 전부를 매수 공개매수기간 %s ~ %s</P></DOCUMENT>",
			offerWon, startDt.ISO(), endDt.ISO())
	}

	docs2022 := []mockDoc{
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000001", dates2022[0].Compact()), RceptDt: dates2022[0].Compact(),
			},
			xml: mkTenderXML(9_500, dates2022[0], dates2022[6]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930",
				ReportNm: "[기재정정]공개매수신고서", RceptNo: fmt.Sprintf("%s000002", dates2022[0].Compact()), RceptDt: dates2022[0].Compact(),
			},
			xml: mkTenderXML(12_500, dates2022[0], dates2022[6]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "K", CorpName: "에코프로비엠", CorpCode: "01133217", StockCode: "247540",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000003", dates2022[7].Compact()), RceptDt: dates2022[7].Compact(),
			},
			xml: mkTenderXML(150_000, dates2022[7], dates2022[13]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "NAVER", CorpCode: "00266961", StockCode: "035420",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000004", dates2022[14].Compact()), RceptDt: dates2022[14].Compact(),
			},
			xml: mkTenderXML(25_000, dates2022[14], dates2022[20]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "E", CorpName: "상폐대상코스닥", CorpCode: "00999999", StockCode: "086520",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000005", dates2022[21].Compact()), RceptDt: dates2022[21].Compact(),
			},
			xml: mkTenderXML(13_000, dates2022[21], dates2022[28]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "SK하이닉스", CorpCode: "00164779", StockCode: "000660",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000006", dates2022[28].Compact()), RceptDt: dates2022[28].Compact(),
			},
			xml: mkTenderXML(12_500, dates2022[28], dates2022[34]),
		},
	}

	docs2025 := []mockDoc{
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "삼성전자", CorpCode: "00126380", StockCode: "005930",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000011", dates2025[0].Compact()), RceptDt: dates2025[0].Compact(),
			},
			xml: mkTenderXML(12_500, dates2025[0], dates2025[6]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "K", CorpName: "에코프로비엠", CorpCode: "01133217", StockCode: "247540",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000012", dates2025[7].Compact()), RceptDt: dates2025[7].Compact(),
			},
			xml: mkTenderXML(150_000, dates2025[7], dates2025[13]),
		},
		{
			item: opendart.ListItem{
				CorpCls: "Y", CorpName: "SK하이닉스", CorpCode: "00164779", StockCode: "000660",
				ReportNm: "공개매수신고서", RceptNo: fmt.Sprintf("%s000013", dates2025[14].Compact()), RceptDt: dates2025[14].Compact(),
			},
			xml: mkTenderXML(12_500, dates2025[14], dates2025[20]),
		},
	}

	docZipByRcept := make(map[string][]byte)
	for _, d := range append(append([]mockDoc(nil), docs2022...), docs2025...) {
		docZipByRcept[d.item.RceptNo] = makeMockZipXML(t, d.xml)
	}

	splitEffDate := dates2022[16]
	splitRecordDate := instrument.AddKRXTradingDays(splitEffDate, 1)

	kisPriceAt := func(sym string, dt timeline.Date, adj bool) (int64, bool) {
		if sym == "086520" {
			return 0, false
		}
		if dt.Year() == 2025 {
			switch sym {
			case "005930":
				if !dt.Before(dates2025[3]) {
					return 11_800, true
				}
				return 10_000, true
			case "247540":
				if !dt.Before(dates2025[10]) {
					return 138_100, true
				}
				return 120_100, true
			case "000660":
				if !dt.Before(dates2025[17]) {
					return 11_800, true
				}
				return 10_000, true
			}
			return 10_000, true
		}
		switch sym {
		case "005930":
			if !dt.Before(dates2022[3]) {
				return 11_800, true
			}
			return 10_000, true
		case "247540":
			if !dt.Before(dates2022[10]) {
				return 138_100, true
			}
			return 120_100, true
		case "035420":
			if dt.Before(splitEffDate) {
				if adj {
					return 10_000, true
				}
				return 20_000, true
			}
			if !dt.Before(dates2022[17]) {
				return 11_800, true
			}
			return 10_000, true
		case "000660":
			if !dt.Before(dates2022[31]) {
				return 11_800, true
			}
			return 10_000, true
		}
		return 10_000, true
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/list.json":
			bgnDe := r.URL.Query().Get("bgn_de")
			endDe := r.URL.Query().Get("end_de")
			detailTy := r.URL.Query().Get("pblntf_detail_ty")
			if detailTy != "D004" {
				_ = json.NewEncoder(w).Encode(opendart.ListResp{Status: "013", Message: "no data"})
				return
			}
			var list []opendart.ListItem
			for _, d := range append(append([]mockDoc(nil), docs2022...), docs2025...) {
				if d.item.RceptDt >= bgnDe && d.item.RceptDt <= endDe {
					list = append(list, d.item)
				}
			}
			if len(list) == 0 {
				_ = json.NewEncoder(w).Encode(opendart.ListResp{Status: "013", Message: "no data"})
				return
			}
			_ = json.NewEncoder(w).Encode(opendart.ListResp{
				Status: "000", PageNo: 1, PageCount: 100, TotalCount: len(list), TotalPage: 1, List: list,
			})

		case "/api/document.xml":
			rcept := r.URL.Query().Get("rcept_no")
			zb, ok := docZipByRcept[rcept]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(zb)

		case "/api/fricDecsn.json":
			corpCode := r.URL.Query().Get("corp_code")
			bgnDe := r.URL.Query().Get("bgn_de")
			if corpCode == "00266961" && strings.HasPrefix(bgnDe, "2022") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "000",
					"list": []map[string]string{
						{
							"rcept_no":         fmt.Sprintf("%s000099", dates2022[14].Compact()),
							"rcept_dt":         dates2022[14].Compact(),
							"bfic_tisstk_ostk": "1,000,000",
							"nstk_ostk_cnt":    "1,000,000",
							"nstk_asstd":       splitRecordDate.ISO(),
							"bddd":             dates2022[14].ISO(),
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "013", "message": "no data"})

		case "/api/crDecsn.json", "/api/piicDecsn.json":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "013", "message": "no data"})

		case "/oauth2/tokenP":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "mock-kis-token",
				"expires_in":   3600,
			})

		case "/uapi/domestic-stock/v1/quotations/inquire-price":
			sym := r.URL.Query().Get("FID_INPUT_ISCD")
			mktName := "KOSPI"
			statCode := "51"
			if sym == "247540" {
				mktName = "KOSDAQ"
			} else if sym == "086520" {
				mktName = "KOSDAQ"
				statCode = "58"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rt_cd": "0",
				"output": map[string]string{
					"rprs_mrkt_kor_name": mktName,
					"iscd_stat_cls_code": statCode,
					"stck_prpr":          "10000",
				},
			})

		case "/uapi/domestic-stock/v1/quotations/inquire-daily-itemchartprice":
			sym := r.URL.Query().Get("FID_INPUT_ISCD")
			d1Str := r.URL.Query().Get("FID_INPUT_DATE_1")
			d2Str := r.URL.Query().Get("FID_INPUT_DATE_2")
			isAdj := r.URL.Query().Get("FID_ORG_ADJ_PRC") == "0"
			qFrom, _ := timeline.ParseDate(d1Str)
			qTo, _ := timeline.ParseDate(d2Str)
			var outRows []map[string]string
			for d := qTo; !d.Before(qFrom); d = d.AddDays(-1) {
				if !instrument.IsKRXTradingDay(d) {
					continue
				}
				px, ok := kisPriceAt(sym, d, isAdj)
				if !ok {
					continue
				}
				pxStr := fmt.Sprintf("%d", px)
				outRows = append(outRows, map[string]string{
					"stck_bsop_date": d.Compact(),
					"stck_oprc":      pxStr,
					"stck_hgpr":      pxStr,
					"stck_lwpr":      pxStr,
					"stck_clpr":      pxStr,
					"acml_vol":       "80000",
				})
				if len(outRows) >= 100 {
					break
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"rt_cd":   "0",
				"output2": outRows,
			})

		case "/sise.nhn":
			w.Header().Set("Content-Type", "text/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><protocol><chartdata symbol="086520"></chartdata></protocol>`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("OPENDART_API_KEY", "test-dart-key")
	t.Setenv("OPENDART_BASE_URL", srv.URL)
	t.Setenv("KIS_PAPER_APP_KEY", "test-kis-key")
	t.Setenv("KIS_PAPER_APP_SECRET", "test-kis-secret")
	t.Setenv("KIS_PAPER_ACCOUNT_NO", "50123456-01")
	t.Setenv("KIS_PAPER_BASE_URL", srv.URL)
	t.Setenv("FCHART_BASE_URL", srv.URL)
	t.Setenv("PARANGSAE_CACHE_DIR", t.TempDir())

	workDir := t.TempDir()
	outDir := filepath.Join(workDir, "out")
	krxRawDir := filepath.Join(workDir, "krx_raw")
	if err := os.MkdirAll(krxRawDir, 0o755); err != nil {
		t.Fatal(err)
	}

	kisCacheGuardPath := filepath.Join(outDir, "kis_dual", "086520.json")
	fchartCacheGuardPath := filepath.Join(outDir, "fchart", "086520.json")
	sentinelBytes := []byte("[]\n")
	if err := forward.WriteFileAtomic(kisCacheGuardPath, sentinelBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := forward.WriteFileAtomic(fchartCacheGuardPath, sentinelBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{
		"collect",
		"--from=" + from2022.Compact(),
		"--to=" + to2022.Compact(),
		"--detail-ty=D004",
		"--symbols=086520:KRX_KOSDAQ",
		"--kis",
		"--fchart",
		"--out-dir=" + outDir,
	}); rc != 0 {
		t.Fatalf("expected collect with --detail-ty + --symbols to exit 0, got %d", rc)
	}
	if _, err := os.Stat(filepath.Join(outDir, fmt.Sprintf("dart_d004_%s_%s.json", from2022.Compact(), to2022.Compact()))); err != nil {
		t.Fatalf("expected OpenDART list to be saved even when --symbols is set: %v", err)
	}
	if got, err := os.ReadFile(kisCacheGuardPath); err != nil || !bytes.Equal(got, sentinelBytes) {
		t.Fatalf("kis cache was overwritten on 0-bar response: got=%q err=%v", string(got), err)
	}
	if got, err := os.ReadFile(fchartCacheGuardPath); err != nil || !bytes.Equal(got, sentinelBytes) {
		t.Fatalf("fchart cache was overwritten on 0-bar response: got=%q err=%v", string(got), err)
	}
	_ = os.Remove(kisCacheGuardPath)
	_ = os.Remove(fchartCacheGuardPath)

	gapStreamPath := filepath.Join(workDir, "gap.jsonl")
	gapErr := runCollectWithEnv([]string{
		"--from=" + from2022.Compact(),
		"--to=" + to2022.Compact(),
		"--detail-ty=D004,B001",
		"--kis",
		"--krx-raw-dir=" + krxRawDir,
		"--out-dir=" + outDir,
		"--stream-out=" + gapStreamPath,
	}, collectEnv{store: secrets.Load()}, nil)
	if !errors.Is(gapErr, ErrSurvivorshipGap) {
		t.Fatalf("expected ErrSurvivorshipGap when delisted 086520 CSV is omitted, got %v", gapErr)
	}

	var csvLines []string
	csvLines = append(csvLines, "일자,시가,고가,저가,종가,거래량")
	for i := 0; i <= 24; i++ {
		d := dates2022[i]
		csvLines = append(csvLines, fmt.Sprintf(`"%s","10,000","10,100","9,900","10,000","60,000"`, d.ISO()))
	}
	delistCSVPath := filepath.Join(krxRawDir, "086520.csv")
	if err := os.WriteFile(delistCSVPath, []byte(strings.Join(csvLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeoffStreamPath := filepath.Join(workDir, "dev_writeoff.jsonl")
	if rc := run([]string{
		"collect",
		"--from=" + from2022.Compact(),
		"--to=" + to2022.Compact(),
		"--detail-ty=D004,B001",
		"--kis",
		"--krx-raw-dir=" + krxRawDir,
		"--out-dir=" + outDir,
		"--stream-out=" + writeoffStreamPath,
	}); rc != 0 {
		t.Fatalf("expected collect --stream-out with delisted CSV to exit 0, got %d", rc)
	}
	woStream, _, err := LoadStreamJSONL(writeoffStreamPath)
	if err != nil {
		t.Fatalf("LoadStreamJSONL on writeoff stream failed: %v", err)
	}
	initCash, _ := fixed.CashFromInt(100_000_000)
	woRes, err := engine.Run(woStream, &tenderExchangeStrat{minDiscountBps: 100}, engine.RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
	})
	if err != nil {
		t.Fatalf("engine.Run on writeoff stream failed: %v", err)
	}
	if len(woRes.RejectedOrders) != 0 {
		t.Fatalf("expected 0 tick-grid or order rejections across KOSPI + pre-2023 120,100 KRW KOSDAQ + split + delist, got %+v", woRes.RejectedOrders)
	}
	if len(woRes.FinalLedger.Positions) != 0 {
		t.Fatalf("expected CorpDelist write-off to leave 0 open positions, got %+v", woRes.FinalLedger.Positions)
	}
	var splitBuyQty, splitSellQty int64
	var sawDelistedBuy, sawAmendedSamsungBuy bool
	for _, f := range woRes.Fills {
		if f.Symbol == "005930" && f.Side == ledger.SideBuy {
			sawAmendedSamsungBuy = true
		}
		if f.Symbol == "035420" && f.Side == ledger.SideBuy {
			splitBuyQty = f.Qty.WholeInt()
		}
		if f.Symbol == "035420" && f.Side == ledger.SideSell {
			splitSellQty = f.Qty.WholeInt()
		}
		if f.Symbol == "086520" && f.Side == ledger.SideBuy {
			sawDelistedBuy = true
		}
	}
	if !sawAmendedSamsungBuy {
		t.Fatal("expected Supersedes-linked amendment on 005930 (9500 -> 12500) to trigger buy fill")
	}
	if splitBuyQty <= 0 || splitSellQty != 2*splitBuyQty {
		t.Fatalf("expected 2:1 CorpSplit on 035420 to double shares (%d -> %d)", splitBuyQty, splitSellQty)
	}
	if !sawDelistedBuy {
		t.Fatal("expected buy fill on 086520 before CorpDelist write-off")
	}

	mktMapPath := filepath.Join(workDir, "market_map.json")
	mktMapJSON := fmt.Sprintf(`{"086520":{"market":"KRX_KOSDAQ","is_delisted":true,"delist_date":%q,"cash_per_share":"12500"}}`,
		dates2022[25].ISO())
	if err := os.WriteFile(mktMapPath, []byte(mktMapJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	devStreamPath := filepath.Join(workDir, "dev_buyout.jsonl")
	if rc := run([]string{
		"collect",
		"--from=" + from2022.Compact(),
		"--to=" + to2022.Compact(),
		"--detail-ty=D004,B001",
		"--kis",
		"--krx-raw-dir=" + krxRawDir,
		"--market-map=" + mktMapPath,
		"--out-dir=" + outDir,
		"--stream-out=" + devStreamPath,
	}); rc != 0 {
		t.Fatalf("expected collect dev_buyout stream to exit 0, got %d", rc)
	}

	holdOutDir := filepath.Join(workDir, "out_holdout")
	holdStreamPath := filepath.Join(workDir, "holdout.jsonl")
	if rc := run([]string{
		"collect",
		"--from=" + from2025.Compact(),
		"--to=" + to2025.Compact(),
		"--detail-ty=D004",
		"--kis",
		"--allow-holdout",
		"--out-dir=" + holdOutDir,
		"--stream-out=" + holdStreamPath,
	}); rc != 0 {
		t.Fatalf("expected collect holdout stream to exit 0, got %d", rc)
	}

	preregPath := filepath.Join(workDir, "prereg.md")
	if err := os.WriteFile(preregPath, []byte("# Frozen Wave3 End-to-End Tender Preregistration\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trialLogPath := filepath.Join(workDir, "trials.jsonl")
	receiptPath := filepath.Join(workDir, "verdict.json")
	if rc := run([]string{
		"court",
		"--strategy=tender",
		"--hypothesis=H_W3_E2E_TENDER",
		"--prereg=" + preregPath,
		"--stream=" + devStreamPath,
		"--holdout-stream=" + holdStreamPath,
		"--unlock-holdout",
		"--trial-log=" + trialLogPath,
		"--receipt-out=" + receiptPath,
	}); rc != 0 {
		t.Fatalf("expected end-to-end collect -> court pipeline to exit 0 (PROVEN_VALID), got %d", rc)
	}
	receiptBytes, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	var verdict court.Verdict
	if err := json.Unmarshal(receiptBytes, &verdict); err != nil {
		t.Fatal(err)
	}
	if verdict.Status != court.StatusProvenValid {
		t.Fatalf("expected PROVEN_VALID verdict, got %+v", verdict)
	}
}
