package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func bbBuildCryptoCarryFacts(t *testing.T, start timeline.Date) wp9Facts {
	t.Helper()
	var w wp9Facts
	w.ensureInterner()
	for _, sym := range []string{"BTCUSDT", "ETHUSDT"} {
		spotID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: sym}
		perpID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: sym}
		spotKey := w.interner.Intern(spotID, spec.BoardSPOT)
		perpKey := w.interner.Intern(perpID, spec.BoardPERP)
		basePx := int64(50_000)
		if sym == "ETHUSDT" {
			basePx = 3_000
		}
		rate, _ := fixed.ParseInt128("0.0002")
		for i := 0; i < 16; i++ {
			av := int64(start.KSTMarketCloseMicros()) + int64(i)*3600*1_000_000
			if i == 15 {
				rate, _ = fixed.ParseInt128("-0.0002")
			}
			px := wp9Px(basePx)
			w.facts = append(w.facts,
				timeline.NewBarFact(w.nextTS(av, av), spotKey, timeline.BarPayload{
					Symbol: sym, Date: start, Open: px, High: px, Low: px, Close: px, PrevClose: px,
					Volume: wp9Qty(1_000), Flags: timeline.FactFlagBarVerifiedRaw,
				}),
				timeline.NewBarFact(w.nextTS(av, av), perpKey, timeline.BarPayload{
					Symbol: sym, Date: start, Open: px, High: px, Low: px, Close: px, PrevClose: px,
					Volume: wp9Qty(1_000), Flags: timeline.FactFlagBarVerifiedRaw,
				}),
				timeline.NewMarkIndexFact(w.nextTS(av, av), perpKey, timeline.MarkIndexPayload{
					Mark: px, Index: px, UnderlyingRefClose: px,
				}),
				timeline.NewFundingRateFact(w.nextTS(av, av), perpKey, rate, fixed.Int128{}),
			)
		}
	}
	return w
}

func TestBlackboxAll13StrategiesNonHollowCourtP1P2(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2026, time.January, 2), 30)
	start, d1, d2, d15 := dates[0], dates[1], dates[2], dates[15]

	var etfW wp9Facts
	prevA, prevB, prevC := int64(20_000), int64(30_000), int64(25_000)
	for i, d := range dates {
		curA := 20_000 + int64(i)*200
		curB := 30_000 - int64(i)*100
		curC := 25_000 + int64(i)*150
		etfW.bar(d, "069500", spec.MarketETF, prevA, curA, prevA, true)
		etfW.bar(d, "114800", spec.MarketETF, prevB, curB, prevB, true)
		etfW.bar(d, "148070", spec.MarketETF, prevC, curC, prevC, true)
		prevA, prevB, prevC = curA, curB, curC
	}

	regimeW := etfW.clone()
	for _, d := range dates {
		av := int64(d.KSTMarketCloseMicros())
		regimeW.series(d, av, "VKOSPI", timeline.UnitINDEX, wp9Px(18))
		regimeW.series(d, av, "USDKRW", timeline.UnitINDEX, wp9Px(1330))
		regimeW.series(d, av, "KR_3Y_YIELD", timeline.UnitBPS, wp9Px(350))
	}

	var stockW wp9Facts
	stockW.flatBars(dates, "005930", spec.MarketEquity, 50_000)

	var pairW wp9Facts
	prevLong, prevShort := int64(50_000), int64(50_000)
	for i, d := range dates {
		curLong := 50_000 + int64(i)*1_000
		curShort := 50_000 - int64(i)*500
		pairW.bar(d, "005930", spec.MarketEquity, prevLong, curLong, prevLong, true)
		pairW.bar(d, "000660", spec.MarketEquity, prevShort, curShort, prevShort, true)
		prevLong, prevShort = curLong, curShort
	}

	tenderW := stockW.clone()
	tenderW.disclosure(int64(start.KSTMarketCloseMicros()), "005930", "20260102000001", "", tender.OfferDoc{
		RceptNo: "20260102000001", RceptDate: start, StockCode: "005930",
		OfferPrice: wp9Px(55_000), StartDate: start, EndDate: d15,
		IsCash: true, Condition: tender.ConditionUnconditionalFull,
	})

	rightsW := stockW.clone()
	rightsW.disclosure(int64(start.KSTMarketCloseMicros()), "005930", "20260102000002", "", rights.RightsOfferingDoc{
		RceptNo: "20260102000002", RceptDate: start, StockCode: "005930",
		NewShares: wp9Qty(1000), IssuePrice: wp9Px(40_000), RecordDate: d2, ExRightsDate: d1,
		Method: rights.MethodShareholderAllotment, DiscountBps: fixed.NewSignedBps(2_000),
	})

	buybackW := stockW.clone()
	buybackW.disclosure(int64(start.KSTMarketCloseMicros()), "005930", "20260102000003", "", buyback.Doc{
		RceptNo: "20260102000003", RceptDate: start, StockCode: "005930",
		Action: buyback.ActionAcquire, Shares: 100_000, AmountKRW: 5_000_000_000,
	})

	divW := stockW.clone()
	divW.disclosure(int64(start.KSTMarketCloseMicros()), "005930", "20260102000004", "", governance.Doc{
		RceptNo: "20260102000004", RceptDate: start, StockCode: "005930",
		Kind: governance.EventDividend, RecordDate: wp9KRXCal().AddTradingDays(start, 8), DPS: 2_500,
	})

	cbW := stockW.clone()
	cbW.disclosure(int64(start.KSTMarketCloseMicros()), "005930", "20260102000005", "", mezzanine.Doc{
		RceptNo: "20260102000005", RceptDate: start, StockCode: "005930",
		Bond: mezzanine.BondCB, Kind: mezzanine.EventRefix, PrevPrice: 5_000, ConversionPrice: 4_000, FloorRefixBps: fixed.MustBps(7_000),
	})

	flowW := stockW.clone()
	flowW.seriesSym(start, int64(start.KSTMarketCloseMicros()), "FLOW_FOREIGN_NET_KRW", "005930", timeline.UnitKRW, wp9Px(100))
	flowW.seriesSym(start, int64(start.KSTMarketCloseMicros()), "FLOW_PENSION_NET_KRW", "005930", timeline.UnitKRW, wp9Px(100))
	flowW.seriesSym(d1, int64(d1.KSTMarketCloseMicros()), "FLOW_FOREIGN_NET_KRW", "005930", timeline.UnitKRW, wp9Px(200))
	flowW.seriesSym(d1, int64(d1.KSTMarketCloseMicros()), "FLOW_PENSION_NET_KRW", "005930", timeline.UnitKRW, wp9Px(200))
	flowW.seriesSym(d2, int64(d2.KSTMarketCloseMicros()), "FLOW_FOREIGN_NET_KRW", "005930", timeline.UnitKRW, wp9Px(300))
	flowW.seriesSym(d2, int64(d2.KSTMarketCloseMicros()), "FLOW_PENSION_NET_KRW", "005930", timeline.UnitKRW, wp9Px(300))

	var nxtW wp9Facts
	nxtW.sessionBar(start, "005930", spec.MarketEquity, timeline.FactFlagBarSessionNXTAfter, 50_000, 51_000, 50_000, true)
	nxtW.sessionBar(d1, "005930", spec.MarketEquity, timeline.FactFlagBarSessionNXTAfter, 50_500, 51_000, 51_000, true)
	nxtW.disclosure(int64(start.KSTMarketCloseMicros()), "005930", "20260102000006", "", buyback.Doc{
		RceptNo: "20260102000006", RceptDate: start, StockCode: "005930",
		Action: buyback.ActionAcquire, Shares: 100_000, AmountKRW: 5_000_000_000,
	})

	cryptoW := bbBuildCryptoCarryFacts(t, start)

	cases := []struct {
		name string
		w    wp9Facts
	}{
		{"tender", tenderW},
		{"rights", rightsW},
		{"etf_cta", etfW},
		{"etf_risk_parity", etfW},
		{"regime_switch", regimeW},
		{"residual_mom", pairW},
		{"buyback_cliff", buybackW},
		{"dividend_carry", divW},
		{"cb_refix", cbW},
		{"flow_smart_money", flowW},
		{"nxt_post_disclosure", nxtW},
		{"long_short_pair", pairW},
		{"crypto_funding_carry", cryptoW},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			desc, ok := lookupStrategyByCLIKey(tc.name)
			if !ok {
				t.Fatalf("unknown strategy %q", tc.name)
			}
			if tc.name == "crypto_funding_carry" {
				runBlackboxCryptoCheck(t, desc, &tc.w)
				return
			}
			res, _ := wp9Run(t, &tc.w, desc.Factory())
			if res.FillCount == 0 {
				t.Fatalf("hollow black-box check: strategy %s produced 0 fills", tc.name)
			}
			_, fac := tc.w.memoryFactory()
			req := wp9CourtRequest(t, fac, "dev", desc)
			v, err := court.Judge(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
				t.Fatalf("strategy %s failed P1/P2: %+v", tc.name, v.Propositions)
			}
		})
	}
}

func runBlackboxCryptoCheck(t *testing.T, desc strategyDescriptor, w *wp9Facts) {
	t.Helper()
	facts, meta := w.build(spec.AssetCryptoSpotPerp, "dev")
	meta.BarInterval = "1h"
	fac := forward.NewMemoryFactIteratorFactory(facts, meta)
	spotRealm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDBinance, AccountID: "spot"}
	perpRealm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDBinance, AccountID: "perp"}
	capUSDT := wp9Px(100_000)
	instRealms := map[spec.InstrumentID]spec.Realm{
		{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BTCUSDT"}: spotRealm,
		{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "ETHUSDT"}: spotRealm,
		{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}: perpRealm,
		{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "ETHUSDT"}: perpRealm,
	}
	initCap := map[spec.Realm]map[spec.AssetID]fixed.Int128{
		spotRealm: {spec.AssetUSDT: capUSDT},
		perpRealm: {spec.AssetUSDT: capUSDT},
	}
	sha, _ := strategyCodeSHA256(desc.StrategyID)
	src, _, err := fac.Open("dev", forward.RangeFilter{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := runtime.RunConfig{
		Mode: runtime.RunModeSimulatedBacktest, Registry: wp9Registry(t), Interner: meta.Interner,
		DefaultRealm: spotRealm, DefaultSleeveID: "default", InstrumentRealms: instRealms,
		InitialCapital: initCap, ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
		EvalReturnInterval: spec.ReturnInterval1H, FillDelayBars: 1, CostStressMultiplier: 1,
		LiquidityPolicy: spec.LiquidityVolumeCap, MaxParticipationBps: fixed.MustBps(1000),
	}
	res, err := runtime.Run(context.Background(), cfg, src, desc.Factory())
	if err != nil {
		t.Fatal(err)
	}
	if res.FillCount == 0 {
		t.Fatalf("crypto_funding_carry produced 0 fills")
	}
	v, err := court.Judge(context.Background(), court.TrialRequest{
		Track: court.TrackAlpha, HypothesisID: "bb_nh_crypto", StrategyID: desc.StrategyID,
		StrategyFactory: desc.Factory, StrategyCodeSHA256: sha, Registry: wp9Registry(t),
		FactFactory: fac, DevManifestPath: "dev", AssetClass: spec.AssetCryptoSpotPerp,
		DefaultRealm: spotRealm, InstrumentRealms: instRealms, InitialCapital: initCap,
		ReportingCurrency: spec.AssetUSDT, EvalReturnInterval: spec.ReturnInterval1H,
		LiquidityPolicy: spec.LiquidityVolumeCap, MaxParticipationBps: fixed.MustBps(1000),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[0].Passed || !v.Propositions[1].Passed {
		t.Fatalf("crypto_funding_carry failed P1/P2: %+v", v.Propositions)
	}
}

func TestBlackboxStrategyTargetedCounterexamples(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2026, time.February, 2), 26)
	d0, d1, d2 := dates[0], dates[1], dates[2]

	var zeroFlowW wp9Facts
	zeroFlowW.flatBars(dates[:4], "005930", spec.MarketEquity, 50_000)
	zeroFlowW.seriesSym(d0, int64(d0.KSTMarketCloseMicros()), "FLOW_FOREIGN_NET_KRW", "005930", timeline.UnitKRW, wp9Px(100))
	zeroFlowW.seriesSym(d0, int64(d0.KSTMarketCloseMicros()), "FLOW_PENSION_NET_KRW", "005930", timeline.UnitKRW, wp9Px(100))
	zeroFlowW.seriesSym(d1, int64(d1.KSTMarketCloseMicros()), "FLOW_FOREIGN_NET_KRW", "005930", timeline.UnitKRW, wp9Px(0))
	zeroFlowW.seriesSym(d1, int64(d1.KSTMarketCloseMicros()), "FLOW_PENSION_NET_KRW", "005930", timeline.UnitKRW, wp9Px(100))
	zeroFlowW.seriesSym(d2, int64(d2.KSTMarketCloseMicros()), "FLOW_FOREIGN_NET_KRW", "005930", timeline.UnitKRW, wp9Px(100))
	zeroFlowW.seriesSym(d2, int64(d2.KSTMarketCloseMicros()), "FLOW_PENSION_NET_KRW", "005930", timeline.UnitKRW, wp9Px(100))
	zeroFlowW.seriesSym(d2, int64(d2.KSTMarketCloseMicros())+1, "FLOW_FOREIGN_NET_KRW", "005930", timeline.UnitKRW, wp9Px(200))
	zeroFlowW.seriesSym(d2, int64(d2.KSTMarketCloseMicros())+1, "FLOW_PENSION_NET_KRW", "005930", timeline.UnitKRW, wp9Px(200))
	if zRes, _ := wp9Run(t, &zeroFlowW, newFlowSmartMoneyStrat(3, 2, 10)); zRes.FillCount != 0 {
		t.Fatalf("flow_smart_money must reject exact-zero flow and same-date revision stuffing, got %d fills", zRes.FillCount)
	}

	var nxtBadW wp9Facts
	nxtBadW.sessionBar(d0, "005930", spec.MarketEquity, timeline.FactFlagBarSessionNXTAfter, 50_000, 50_000, 0, true)
	nxtBadW.disclosure(int64(d0.KSTMarketCloseMicros()), "005930", "20260202000001", "", buyback.Doc{
		RceptNo: "20260202000001", RceptDate: d0, StockCode: "005930", Action: buyback.ActionAcquire, Shares: 1000,
	})
	nxtBadW.sessionBar(d1, "005930", spec.MarketEquity, timeline.FactFlagBarSessionNXTAfter, 53_000, 53_000, 50_000, true)
	if nRes, _ := wp9Run(t, &nxtBadW, newNXTPostDisclosureStrat(600, 5)); nRes.FillCount != 0 {
		t.Fatalf("nxt_post_disclosure must reject PrevClose==0 and exact +600bps gap, got %d fills", nRes.FillCount)
	}

	var cbW wp9Facts
	cbW.flatBars(dates, "005930", spec.MarketEquity, 50_000)
	cbW.disclosure(int64(d0.KSTMarketCloseMicros()), "005930", "20260202000010", "", mezzanine.Doc{
		RceptNo: "20260202000010", RceptDate: d0, StockCode: "005930", Bond: mezzanine.BondCB, Kind: mezzanine.EventRefix, PrevPrice: 5_000, ConversionPrice: 5_000, FloorRefixBps: fixed.MustBps(7_000),
	})
	cbW.disclosure(int64(d1.KSTMarketCloseMicros()), "005930", "20260203000011", "", mezzanine.Doc{
		RceptNo: "20260203000011", RceptDate: d1, StockCode: "005930", Bond: mezzanine.BondCB, Kind: mezzanine.EventRefix, PrevPrice: 5_000, ConversionPrice: 4_000, FloorRefixBps: fixed.MustBps(7_000),
	})
	cbW.disclosure(int64(d2.KSTMarketCloseMicros()), "005930", "20260204000012", "20260203000011", mezzanine.Doc{
		RceptNo: "20260204000012", RceptDate: d2, StockCode: "005930", Bond: mezzanine.BondCB, Kind: mezzanine.EventRefix, PrevPrice: 5_000, ConversionPrice: 4_000, FloorRefixBps: fixed.MustBps(7_000),
	})
	if cbRes, _ := wp9Run(t, &cbW, newCBRefixStrat(20)); cbRes.FillCount != 2 {
		t.Fatalf("cb_refix must ignore zero-change refix and NOT re-enter on superseded amendment after exit (want 2 fills, got %d)", cbRes.FillCount)
	}

	futureEv := int64(timeline.MakeDate(2026, time.January, 5).KSTMarketCloseMicros())
	earlyAv := int64(timeline.MakeDate(2026, time.January, 2).KSTMarketCloseMicros())
	if _, err := timeline.NewStream([]timeline.Fact{
		timeline.NewBarFact(timeline.Timestamps{SourceEvent: futureEv, SourceAvailable: earlyAv, LocalReceived: earlyAv, IngestSeq: 1}, 1, timeline.BarPayload{Close: wp9Px(50_000)}),
	}); !errors.Is(err, timeline.ErrAcausalTimestamp) {
		t.Fatalf("expected ErrAcausalTimestamp when SourceAvailable < SourceEvent, got %v", err)
	}

	csvPath := filepath.Join(t.TempDir(), "retro.csv")
	csvContent := "series,symbol,date,available_ts,unit,value\nFLOW_FOREIGN_NET_KRW,005930,2024-12-30,2025-01-05T18:00:00+09:00,KRW,1000\n"
	if err := os.WriteFile(csvPath, []byte(csvContent), 0o600); err != nil {
		t.Fatal(err)
	}
	var logBuf bytes.Buffer
	outDir := t.TempDir()
	m := newWP5Market(t)
	m.kisRows["005930"] = wp5FlatRows(timeline.MakeDate(2024, time.December, 2), timeline.MakeDate(2024, time.December, 30), 50_000)
	srv := m.start()
	err := runCollectWithEnv([]string{
		"--symbols", "005930:KOSPI",
		"--from", "20241201",
		"--to", "20241231",
		"--kis",
		"--out-dir", outDir,
		"--manifest-out", filepath.Join(outDir, "manifest.json"),
		"--cache-dir", t.TempDir(),
		"--series-csv", csvPath,
	}, wp5Env(t, srv, wp5KST(2025, time.January, 10, 12, 0)), slog.New(slog.NewTextHandler(&logBuf, nil)))
	if err == nil || !strings.Contains(err.Error(), "holdout series") {
		t.Fatalf("expected retroactive available_ts in --series-csv blocked by holdout gate, got err=%v logs=%s", err, logBuf.String())
	}
}
