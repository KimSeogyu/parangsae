package ledger

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestShortLedgerOpenCoverMaturityAndLocateRules(t *testing.T) {
	reg := buildTestRegistry(t)
	krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	interner := newKRXInterner(krxStock)

	gLive, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvLive, AccountID: "acct_live"}, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	t0 := testTimeUs(2024, time.March, 4, 2)
	_, err = gLive.ApplyBootstrap(BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "s1",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(5_000_000)},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = gLive.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideSell,
		Qty: mustInt128(10), Price: mustInt128(10_000),
	})
	if !errors.Is(err, ErrLocateRequired) {
		t.Fatalf("expected ErrLocateRequired in live env without LocateID, got %v", err)
	}

	entries, err := gLive.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideSell,
		Qty: mustInt128(10), Price: mustInt128(10_000), Fee: mustInt128(100), LocateID: "LOC-1",
	})
	if err != nil {
		t.Fatalf("short open with locate_id: %v", err)
	}
	assertEntriesBalanced(t, entries)
	lots := gLive.ShortLots("s1", krxStock)
	if len(lots) != 1 || lots[0].LocateID != "LOC-1" || lots[0].Qty.Cmp(mustInt128(10)) != 0 {
		t.Fatalf("unexpected short lots: %+v", lots)
	}

	marks := func(id spec.InstrumentID) (MarkQuote, bool) {
		if id == krxStock {
			return MarkQuote{AskPrice: mustInt128(10_500), BidPrice: mustInt128(10_400), TsUtcUs: t0}, true
		}
		return MarkQuote{}, false
	}
	mm, err := defaultMarginRule{}.MaintenanceMargin(spec.MarginContext{
		Listing: spec.ListingSpec{
			InstrumentID: krxStock, AllowShort: true,
			ShortInitialMarginBps: fixed.MustBps(2000), ShortMaintenanceCollateralBps: fixed.NewSignedBps(14000),
		},
		PositionQty: mustInt128(-10), MarkPrice: mustInt128(10_500), ShortLiability: mustInt128(100_000),
	})
	if err != nil || mm.Cmp(mustInt128(42_000)) != 0 {
		t.Fatalf("expected KRX short MM 42000 (140%% of 105000 - 105000), got %s err=%v", mm, err)
	}
	free, err := gLive.FreeMargin(MarginQuery{NowUs: t0, Asset: spec.AssetKRW, Marks: marks})
	if err != nil {
		t.Fatalf("FreeMargin: %v", err)
	}
	if free.Sign() <= 0 {
		t.Fatalf("expected positive FreeMargin, got %s", free)
	}

	coverEntries, err := gLive.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideBuy,
		Qty: mustInt128(10), Price: mustInt128(9_000), Fee: mustInt128(90),
	})
	if err != nil {
		t.Fatalf("short cover: %v", err)
	}
	assertEntriesBalanced(t, coverEntries)
	if len(gLive.ShortLots("s1", krxStock)) != 0 {
		t.Fatalf("expected all short lots covered")
	}
	assertGLConserved(t, gLive)
}

func TestShortBorrowFeePayableOffsetAndCorpActionRules(t *testing.T) {
	reg := buildTestRegistry(t)
	krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	krxChild := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005931"}
	interner := newKRXInterner(krxStock, krxChild)

	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "short_ca"}, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	t0 := testTimeUs(2024, time.March, 4, 2)
	_, err = g.ApplyBootstrap(BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "s1",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(100)},
		Positions: []BootstrapPosition{{
			SleeveID: "s1", InstrumentID: krxStock, SignedQty: mustInt128(-10), AvgEntry: mustInt128(10_000),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	t1 := testTimeUs(2024, time.March, 14, 2)
	marks := func(id spec.InstrumentID) (MarkQuote, bool) {
		if id == krxStock {
			return MarkQuote{AskPrice: mustInt128(12_000), TsUtcUs: t1}, true
		}
		return MarkQuote{}, false
	}
	bfAccrual, err := g.ApplyBorrowFee(BorrowFeePosting{AvailUs: t1, SleeveID: "s1", InstrumentID: krxStock, Marks: marks})
	if err != nil || len(bfAccrual) != 1 {
		t.Fatalf("ApplyBorrowFee accrual: %v len=%d", err, len(bfAccrual))
	}
	ovrFee := mustInt128(500)
	bfOvr, err := g.ApplyBorrowFee(BorrowFeePosting{AvailUs: t1, SleeveID: "s1", InstrumentID: krxStock, SettledOverride: &ovrFee})
	if err != nil || len(bfOvr) != 1 {
		t.Fatalf("ApplyBorrowFee override: %v", err)
	}
	bpKey := CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetKRW, InstrumentID: krxStock, Bucket: BucketBorrowPayable}
	if g.Balance(bpKey).Sign() <= 0 {
		t.Fatalf("expected unpaid BorrowPayable when settled cash=100, got %s", g.Balance(bpKey))
	}

	if _, err := g.ApplyExternalCashFlow(CashFlowPosting{
		AvailUs: t1, SleeveID: "s1", Asset: spec.AssetKRW, Delta: mustInt128(10_000), ReasonCode: "topup",
	}); err != nil {
		t.Fatal(err)
	}
	if !g.Balance(bpKey).IsZero() {
		t.Fatalf("expected incoming cash to auto-offset BorrowPayable, remaining %s", g.Balance(bpKey))
	}

	pilEntries, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t1, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionCashDividend, CashPerShare: mustInt128(500),
	})
	if err != nil || len(pilEntries) != 1 {
		t.Fatalf("short dividend PIL: %v", err)
	}

	splitEntries, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t1, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionSplit, Num: 2, Den: 1,
	})
	if err != nil || len(splitEntries) != 1 {
		t.Fatalf("short 2:1 integer split: %v", err)
	}
	shortInvKey := CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: "005930", InstrumentID: krxStock, Bucket: BucketShortInventory}
	if g.Balance(shortInvKey).Cmp(mustInt128(20)) != 0 {
		t.Fatalf("expected 20 short shares after 2:1 split, got %s", g.Balance(shortInvKey))
	}

	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t1, SleeveID: "s1", InstrumentID: krxStock, EntitlementInstrumentID: krxChild,
		Kind: timeline.CorpActionSpinoff, Num: 1, Den: 5,
	}); !errors.Is(err, ErrShortCorpActionConflict) {
		t.Fatalf("expected ErrShortCorpActionConflict on spinoff, got %v", err)
	}
	if entries, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t1, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionTenderProRata,
		Num: 1, Den: 2, CashPerShare: mustInt128(10_000),
	}); err != nil || len(entries) != 0 {
		t.Fatalf("expected long-only no-op (nil, nil) on CA 110 with only short, got %v err=%v", entries, err)
	}
	assertGLConserved(t, g)
}
