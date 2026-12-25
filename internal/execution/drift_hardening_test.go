package execution

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestDriftHardeningWSControlWALKindPrevalidateFSMAndCodecs(t *testing.T) {
	reg, err := spec.LoadRegistry("../../spec/markets")
	if err != nil {
		t.Fatal(err)
	}
	interner := spec.NewMutableInternerFrom(nil)
	realm := spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "acct1"}
	id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	key := interner.Intern(id, spec.BoardPERP)

	st, err := runtime.NewRuntimeState(runtime.RunConfig{
		Mode: runtime.RunModeOnline, Registry: reg, Interner: interner, DefaultRealm: realm,
		DefaultSleeveID: "DEFAULT", ReportingCurrency: spec.AssetUSDT, BarInterval: "1h",
	}, noopFlattenStrategy{})
	if err != nil {
		t.Fatal(err)
	}

	ts := timeline.Timestamps{SourceEvent: 1_700_000_000_000_000, SourceAvailable: 1_700_000_000_000_000, LocalReceived: 1_700_000_000_000_000, IngestSeq: 1}
	qty, _ := fixed.ParseInt128("0.5")
	px, _ := fixed.Int128FromInt(50_000)

	illegalAck := timeline.NewControlFact(ts, timeline.FactOrderAck, key, timeline.ControlMeta{
		RealmKey: realm.String(), ClientOrderID: "never-dispatched", VenueOrderID: "v-bad",
	})
	if err := prevalidateStateFact(st, reg, illegalAck); err == nil {
		t.Fatal("expected prevalidateStateFact to reject illegal StateNone -> OrderAck transition before WAL write")
	}

	wsFill := timeline.NewControlFact(ts, timeline.FactOrderFill, key, timeline.ControlMeta{
		RealmKey: realm.String(), ClientOrderID: "ord-ws", VenueOrderID: "v-1", VenueFillID: "fill-1",
		Qty: qty, Price: px, FeeAsset: string(spec.AssetUSDT),
	})
	if got := walKindForFeedFact(wsFill); got != WALKindFill {
		t.Fatalf("walKindForFeedFact(FactOrderFill) = %q, want %q", got, WALKindFill)
	}
	rec, err := EncodeFactWALRecord(wsFill, WALTransition{Kind: walKindForFeedFact(wsFill)}, interner)
	if err != nil {
		t.Fatalf("EncodeFactWALRecord(wsFill): %v", err)
	}
	decoded, ok, err := DecodeWALRecordToFact(rec, interner)
	if err != nil || !ok || decoded.Kind != timeline.FactOrderFill {
		t.Fatalf("DecodeWALRecordToFact(wsFill): ok=%v kind=%v err=%v", ok, decoded.Kind, err)
	}
	if meta, has := decoded.ControlMeta(); !has || meta.VenueFillID != "fill-1" {
		t.Fatalf("wsFill ControlMeta lost on WAL roundtrip: %+v", meta)
	}

	wsLiq := timeline.NewControlFact(ts, timeline.FactLiquidationOrADL, key, timeline.ControlMeta{
		RealmKey: realm.String(), VenueEventID: "hl:liq:99", Qty: qty, Price: px, FeeAsset: string(spec.AssetUSDC),
	})
	if got := walKindForFeedFact(wsLiq); got != WALKindLedgerEvent {
		t.Fatalf("walKindForFeedFact(FactLiquidationOrADL) = %q, want %q", got, WALKindLedgerEvent)
	}

	if encodeOrderTypeUint8(spec.OrderStopLimit) != 3 {
		t.Fatalf("encodeOrderTypeUint8(OrderStopLimit) = %d, want 3", encodeOrderTypeUint8(spec.OrderStopLimit))
	}
	for tif, want := range map[spec.TimeInForce]uint8{
		spec.TIFGTC: 1, spec.TIFIOC: 2, spec.TIFFOK: 3, spec.TIFPostOnly: 4, spec.TIFDay: 5, spec.TIFMOO: 6, spec.TIFMOC: 7,
	} {
		if got := encodeTIFUint8(tif); got != want {
			t.Fatalf("encodeTIFUint8(%s) = %d, want %d", tif, got, want)
		}
	}
}

func TestDriftCleanupFXPivotAndBinanceFlattenMarketType(t *testing.T) {
	usdKrw, _ := fixed.Int128FromInt(1400)
	usdcUsd, _ := fixed.ParseInt128("1")
	fx := NewFXLookup(map[string]runtime.FXSnapshot{
		"USD/KRW":  {Rate: usdKrw, TsUtcUs: 200},
		"USDC/USD": {Rate: usdcUsd, TsUtcUs: 100},
	}, 300)
	rate, ts, ok := fx(spec.AssetUSDC, spec.AssetKRW)
	if !ok || rate.Cmp(usdKrw) != 0 || ts != 100 {
		t.Fatalf("3-step FX pivot USDC->USD->KRW got (%s, %d, %v), want (%s, 100, true)", rate, ts, ok, usdKrw)
	}

	_, err := openFlattenPorts(EmergencyFlattenRequest{
		Realm: spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDBinance, AccountID: "b1"},
		PortFactory: func(spec.Realm, spec.MarketType) (VenuePorts, error) {
			return VenuePorts{}, nil
		},
	}, nil)
	if err == nil {
		t.Fatal("expected Binance openFlattenPorts with empty interner and empty MarketType to return UsageError")
	}
}
