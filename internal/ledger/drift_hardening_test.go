package ledger

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func TestDriftHardeningMarkQuoteSnakeCaseJSON(t *testing.T) {
	px, err := fixed.ParseInt128("100.5")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(MarkQuote{Price: px, TsUtcUs: 123456})
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, `"price"`) || !strings.Contains(s, `"ts_utc_us"`) {
		t.Fatalf("MarkQuote missing snake_case tags: %s", s)
	}
	if strings.Contains(s, `"Price"`) || strings.Contains(s, `"bid_price"`) || strings.Contains(s, `"has_bid"`) {
		t.Fatalf("MarkQuote unexpected PascalCase or non-omitted empty fields: %s", s)
	}
}

func TestDriftHardeningBootstrapUnsettledOverrideAndCrossMarginOpen(t *testing.T) {
	reg, err := spec.LoadRegistry("../../spec/markets")
	if err != nil {
		t.Fatal(err)
	}
	interner := spec.NewMutableInternerFrom(nil)
	krxRealm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDKRX, AccountID: "a1"}
	gl, err := NewGLControl(krxRealm, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	unsettled, _ := fixed.Int128FromInt(500_000)
	if _, err := gl.ApplyBootstrap(BootstrapRequest{
		AvailUs: 1_700_000_000_000_000, DefaultSleeveID: "s1",
		UnsettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: unsettled},
		Correlation:       spec.CorrelationEnvelope{Realm: krxRealm, SleeveID: "s1"},
	}); err != nil {
		t.Fatalf("ApplyBootstrap: %v", err)
	}
	if _, err := gl.ApplySettlement(SettlementRequest{
		AvailUs: 1_700_000_100_000_000, SleeveID: "s1", Asset: spec.AssetKRW,
		SettledOverride: &unsettled,
		Correlation:     spec.CorrelationEnvelope{Realm: krxRealm, SleeveID: "s1"},
	}); err != nil {
		t.Fatalf("ApplySettlement override on bootstrapped unsettled cash failed: %v", err)
	}
	gotSettled := gl.Balance(CoAKey{Realm: krxRealm, SleeveID: "s1", AssetID: spec.AssetKRW, Bucket: BucketSettledCash})
	if gotSettled.Cmp(unsettled) != 0 {
		t.Fatalf("settled cash = %s, want %s", gotSettled, unsettled)
	}

	binRealm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDBinance, AccountID: "b1"}
	bgl, err := NewGLControl(binRealm, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	perpID := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	qty, _ := fixed.ParseInt128("1")
	px, _ := fixed.Int128FromInt(50_000)
	if _, err := bgl.ApplyFill(FillPosting{
		AvailUs: 1_700_000_000_000_000, SleeveID: "s1", InstrumentID: perpID, Side: spec.SideBuy,
		Qty: qty, Price: px, MarkPrice: px, FeeAsset: spec.AssetUSDT,
		Correlation: spec.CorrelationEnvelope{Realm: binRealm, SleeveID: "s1", InstrumentID: perpID},
	}); err != nil {
		t.Fatalf("MarginCross open should not fail with SettledCash floor: %v", err)
	}
}
