package runtime

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestDriftHardeningLockedCollateralQuoteClampAndAutoCancel(t *testing.T) {
	reg, err := spec.LoadRegistry("../../spec/markets")
	if err != nil {
		t.Fatal(err)
	}
	interner := spec.NewMutableInternerFrom(nil)
	realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "acct1"}
	id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	key := interner.Intern(id, spec.BoardPERP)
	initUSDT, _ := fixed.Int128FromInt(100_000)
	st, err := NewRuntimeState(RunConfig{
		Mode: RunModeOnline, Registry: reg, Interner: interner, DefaultRealm: realm,
		DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
		InitialCapital: map[spec.Realm]map[spec.AssetID]fixed.Int128{realm: {spec.AssetUSDT: initUSDT}},
	}, &scriptStrategy{})
	if err != nil {
		t.Fatal(err)
	}

	ts1 := timeline.Timestamps{SourceEvent: 1_700_000_000_000_000, SourceAvailable: 1_700_000_000_000_000, LocalReceived: 1_700_000_000_000_000, IngestSeq: 1}
	bid1, _ := fixed.Int128FromInt(100)
	ask1, _ := fixed.Int128FromInt(105)
	if _, err := Step(st, timeline.NewQuoteL1Fact(ts1, key, timeline.QuoteL1Payload{BidPrice: bid1, AskPrice: ask1})); err != nil {
		t.Fatal(err)
	}
	ts2 := timeline.Timestamps{SourceEvent: 1_700_000_001_000_000, SourceAvailable: 1_700_000_001_000_000, LocalReceived: 1_700_000_001_000_000, IngestSeq: 2}
	lowAsk, _ := fixed.Int128FromInt(95)
	if _, err := Step(st, timeline.NewQuoteL1Fact(ts2, key, timeline.QuoteL1Payload{AskPrice: lowAsk})); err != nil {
		t.Fatal(err)
	}
	mq, ok := st.markLookup(id)
	if !ok || mq.BidPrice.Cmp(lowAsk) != 0 || mq.BidTsUtcUs != ts1.SourceAvailable {
		t.Fatalf("ask-only conservative clamp failed: bid=%s (want %s) bidTs=%d (want %d)", mq.BidPrice, lowAsk, mq.BidTsUtcUs, ts1.SourceAvailable)
	}

	qty, _ := fixed.ParseInt128("1")
	px, _ := fixed.Int128FromInt(50_000)
	disp := timeline.NewControlFact(ts2, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionSubmit,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "ord-1",
		Side: encodeSide(spec.SideBuy), OrderType: encodeOrderType(spec.OrderLimit), TIF: encodeTIF(spec.TIFGTC),
		Qty: qty, LimitPrice: px,
	})
	if _, err := Step(st, disp); err != nil {
		t.Fatal(err)
	}
	latch := timeline.NewControlFact(ts2, timeline.FactOrderDispatched, key, timeline.ControlMeta{
		ControlSource: timeline.ControlSourceOperator, OrderAction: timeline.OrderActionCancel,
		CancelStage: timeline.CancelStageLatched, CancelSticky: true,
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "ord-1",
	})
	if _, err := Step(st, latch); err != nil {
		t.Fatal(err)
	}
	ack := timeline.NewControlFact(ts2, timeline.FactOrderAck, key, timeline.ControlMeta{
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "ord-1", VenueOrderID: "v-1",
	})
	out, err := Step(st, ack)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Intents) != 1 || out.Intents[0].Intent.Action != IntentCancel || !out.Intents[0].Intent.CancelSticky {
		t.Fatalf("expected auto-emitted sticky IntentCancel on ack after CancelRequested, got %+v", out.Intents)
	}

	fill := timeline.NewControlFact(ts2, timeline.FactOrderFill, key, timeline.ControlMeta{
		RealmKey: realm.String(), SleeveID: "DEFAULT", ClientOrderID: "ord-1", VenueOrderID: "v-1",
		VenueFillID: "f-1", Qty: qty, Price: px, FeeAsset: string(spec.AssetUSDT),
	})
	if _, err := Step(st, fill); err != nil {
		t.Fatal(err)
	}
	if locked := st.View().LockedCollateral(realm, spec.AssetUSDT); locked.Sign() <= 0 {
		t.Fatalf("expected non-zero PortfolioView.LockedCollateral after perp fill, got %s", locked)
	}
}

func TestDriftCleanupLimitBarOpenCrossTakerAndShortReserve(t *testing.T) {
	openPx, _ := fixed.Int128FromInt(100)
	limPx, _ := fixed.Int128FromInt(105)
	wo := WorkingOrderView{Side: spec.SideBuy, OrderType: spec.OrderLimit, TIF: spec.TIFGTC, LimitPrice: limPx}
	bar := timeline.BarPayload{Open: openPx, High: limPx, Low: openPx, Close: openPx}
	px, isMaker, reason := limitBarFillPrice(wo, bar)
	if reason != "" || px.Cmp(openPx) != 0 || isMaker {
		t.Fatalf("immediate bar-open cross expected taker fill at %s, got px=%s isMaker=%v reason=%q", openPx, px, isMaker, reason)
	}

	reg, err := spec.LoadRegistry("../../spec/markets")
	if err != nil {
		t.Fatal(err)
	}
	interner := spec.NewMutableInternerFrom(nil)
	realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDKRX, AccountID: "krx1"}
	id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	interner.Intern(id, spec.BoardKOSPI)
	st, err := NewRuntimeState(RunConfig{
		Mode: RunModeOnline, Registry: reg, Interner: interner, DefaultRealm: realm,
		DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetKRW, BarInterval: "1d",
	}, &scriptStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	venue, _ := reg.Venue(spec.VenueIDKRX)
	listing, _ := st.listingAt(id, 1_700_000_000_000_000)
	listing.AllowShort = true
	listing.ShortInitialMarginBps = fixed.MustBps(2000)
	qty, _ := fixed.Int128FromInt(10)
	refPx, _ := fixed.Int128FromInt(1000)
	im := estimateIntentIM(st, Intent{
		Realm: realm, InstrumentID: id, Side: spec.SideSell, OrderType: spec.OrderLimit, Qty: qty,
	}, refPx, preTradeEnv{listing: listing, venue: venue})
	wantIM, _ := fixed.Int128FromInt(2000)
	if im.Cmp(wantIM) != 0 {
		t.Fatalf("KRX short estimateIntentIM = %s, want %s", im, wantIM)
	}
}
