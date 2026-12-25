package hyperliquid

import (
	"encoding/json"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestDriftHardeningWSUserFillLiquidationEmitsLiquidationFact(t *testing.T) {
	cal, err := spec.CalendarByName("24x7")
	if err != nil {
		t.Fatal(err)
	}
	feed := &WSFeed{
		client: &Client{
			cfg: Config{
				Realm: spec.Realm{Env: spec.EnvPaper, VenueID: spec.VenueIDHyperliquid, AccountID: "hl1"},
			},
			metaByCoin: map[string]spec.InstrumentID{
				"BTC": {VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"},
			},
			cloids: newCloidMap(),
		},
		cal: cal,
	}
	payload := json.RawMessage(`{"isSnapshot":false,"fills":[{"coin":"BTC","px":"95000","sz":"0.1","side":"A","time":1700000000000,"fee":"2.5","feeToken":"USDC","oid":42,"tid":777,"liquidation":{"liquidatedUser":"0xabc"}}]}`)
	evs, err := feed.parseWSUserFills(payload)
	if err != nil {
		t.Fatalf("parseWSUserFills: %v", err)
	}
	if len(evs) != 1 {
		t.Fatalf("expected 1 event, got %d", len(evs))
	}
	if evs[0].Fact.Kind != timeline.FactLiquidationOrADL {
		t.Fatalf("expected FactLiquidationOrADL for WS liquidation fill, got %v", evs[0].Fact.Kind)
	}
	meta, ok := evs[0].Fact.ControlMeta()
	if !ok || meta.VenueEventID != "hl:liq:777" {
		t.Fatalf("expected VenueEventID hl:liq:777, got %+v", meta)
	}
}
