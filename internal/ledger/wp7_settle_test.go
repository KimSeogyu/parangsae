package ledger

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func wp7GLWithPositions(t *testing.T, n int) *GLControl {
	t.Helper()
	var instruments []spec.InstrumentSpec
	var listings []spec.ListingSpec
	interner := spec.NewMutableInternerFrom(nil)
	var positions []BootstrapPosition
	t0 := testTimeUs(2024, time.March, 4, 2)
	tick := []spec.TickBand{{MinPrice: fixed.Int128{}, TickSize: mustInt128(1)}}
	for i := range n {
		sym := "S" + strconv.Itoa(i)
		id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: sym}
		instruments = append(instruments, spec.InstrumentSpec{
			InstrumentID: id, Board: spec.BoardKOSPI, AssetClass: spec.AssetKRXEquity, UnderlyingCode: sym, BaseCurrency: spec.AssetID(sym),
		})
		listings = append(listings, spec.ListingSpec{
			InstrumentID: id, Board: spec.BoardKOSPI, EffectiveFrom: "2020-01-01T00:00:00Z", TickTable: tick, LotStep: mustInt128(1),
			QuoteAsset: spec.AssetKRW, MarginAsset: spec.AssetKRW, MarginMode: spec.MarginCashOnly, SellTaxSchedule: "none",
			MaxMarkStalenessSessions: 1, UnderlyingReferenceCalendar: "KRX",
		})
		interner.Intern(id, spec.BoardKOSPI)
		positions = append(positions, BootstrapPosition{
			SleeveID: "s1", InstrumentID: id, SignedQty: mustInt128(30), AvgEntry: mustInt128(1_000),
		})
	}
	reg, err := spec.NewRegistry(
		[]spec.VenueSpec{{
			VenueID: spec.VenueIDKRX, ProtocolClass: spec.OrderBookProtocol, SettlementCycle: spec.SettlementT2,
			AccountBaseCurrency: spec.AssetKRW, ExecutionCalendar: "KRX",
			RolloverRule: spec.RolloverRule{Timezone: "UTC", Hour: 0, Minute: 0},
			AllowedTIFs:  []spec.TimeInForce{spec.TIFDay}, MaxFXStalenessSessions: 1, MaxFeedSilence: "1m",
		}},
		instruments,
		listings,
	)
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "acct_wp7"}, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.ApplyBootstrap(BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "s1",
		SettledBalances:   map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(1_000_000)},
		UnsettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(2)},
		Positions:         positions,
	}); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestWP7SettlePendingAllocationsDoNotScaleWithPositions(t *testing.T) {
	tDue := testTimeUs(2024, time.March, 6, 0)
	tLater := testTimeUs(2024, time.March, 8, 0)
	id0 := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "S0"}
	gFew := wp7GLWithPositions(t, 1)
	gMany := wp7GLWithPositions(t, 256)

	runSettle := func(g *GLControl) int {
		var failed error
		n := testing.AllocsPerRun(20, func() {
			g.pendingSettlements = append(g.pendingSettlements[:0],
				PendingSettlement{ID: 1, SleeveID: "s1", SourceKind: SettlementLongSale, Asset: spec.AssetKRW, InstrumentID: id0, MaturityAvailUs: tDue, RemainingAmount: mustInt128(1)},
				PendingSettlement{ID: 2, SleeveID: "s1", SourceKind: SettlementLongSale, Asset: spec.AssetKRW, InstrumentID: id0, MaturityAvailUs: tLater, RemainingAmount: mustInt128(1)},
			)
			g.balances[CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetKRW, Bucket: BucketUnsettledCash}] = mustInt128(2)
			if _, err := g.ApplySettlement(SettlementRequest{AvailUs: tDue}); err != nil {
				failed = err
			}
		})
		if failed != nil {
			t.Fatalf("ApplySettlement: %v", failed)
		}
		return int(n)
	}

	few := runSettle(gFew)
	many := runSettle(gMany)
	if many > few+4 {
		t.Fatalf("ApplySettlement allocations scale with open positions: 1 pos=%d allocs, 256 pos=%d allocs", few, many)
	}
}

func TestWP7SettlePendingOverflowLeavesLedgerUnchanged(t *testing.T) {
	g := wp7GLWithPositions(t, 3)
	tDue := testTimeUs(2024, time.March, 6, 0)
	tLater := testTimeUs(2024, time.March, 8, 0)
	id0 := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "S0"}

	nearMax := fixed.Int128FromRaw(1)
	for range 126 {
		nearMax, _ = nearMax.Add(nearMax)
	}
	deltaCash, _ := nearMax.Sub(mustInt128(1_000_000))
	cashKey := CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetKRW, Bucket: BucketSettledCash}
	picKey := CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetKRW, Bucket: BucketPaidInCapital}
	unsettledKey := CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetKRW, Bucket: BucketUnsettledCash}
	g.balances[cashKey], _ = g.balances[cashKey].Add(deltaCash)
	g.balances[picKey], _ = g.balances[picKey].Add(deltaCash)
	extraUnsettled := mustInt128(1_000)
	g.balances[unsettledKey], _ = g.balances[unsettledKey].Add(extraUnsettled)
	g.balances[picKey], _ = g.balances[picKey].Add(extraUnsettled)
	g.pendingSettlements = []PendingSettlement{
		{ID: 1, SleeveID: "s1", SourceKind: SettlementLongSale, Asset: spec.AssetKRW, InstrumentID: id0, MaturityAvailUs: tDue, RemainingAmount: nearMax},
		{ID: 2, SleeveID: "s1", SourceKind: SettlementLongSale, Asset: spec.AssetKRW, InstrumentID: id0, MaturityAvailUs: tLater, RemainingAmount: mustInt128(5)},
	}
	before, err := g.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.ApplySettlement(SettlementRequest{AvailUs: tDue}); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected fixed.ErrOverflow on overflow settlement, got %v", err)
	}
	after, err := g.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if len(after.PendingSettlements) != len(before.PendingSettlements) || g.settledCash("s1", spec.AssetKRW).Cmp(nearMax) != 0 {
		t.Fatalf("ledger state mutated after failed ApplySettlement")
	}
}
