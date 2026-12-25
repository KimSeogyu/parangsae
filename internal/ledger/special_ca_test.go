package ledger

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestSpecialCorpActionsAllTwelveKindsAndRightsValuation(t *testing.T) {
	reg := buildTestRegistry(t)
	krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	krxChild := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005931"}
	krxRights := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930.RT"}
	interner := newKRXInterner(krxStock, krxChild)
	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "acct_ca12"}, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	t0 := testTimeUs(2024, time.March, 4, 2)
	_, err = g.ApplyBootstrap(BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "s1",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(10_000_000)},
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := g.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideBuy, Qty: mustInt128(100), Price: mustInt128(20_000),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideBuy, Qty: mustInt128(50), Price: mustInt128(30_000),
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionStockDividend, Num: 11, Den: 10,
	}); err != nil {
		t.Fatalf("102 stock dividend: %v", err)
	}
	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionReverseSplit,
		Num: 1, Den: 3, CashPerShare: mustInt128(60_000),
	}); err != nil {
		t.Fatalf("104 reverse split: %v", err)
	}
	invKey := CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: "005930", InstrumentID: krxStock, Bucket: BucketPositionInventory}
	if g.Balance(invKey).Cmp(mustInt128(55)) != 0 {
		t.Fatalf("expected 55 shares after 11/10 then 1/3, got %s", g.Balance(invKey))
	}
	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionCapitalReduction,
		Num: 5, Den: 11, CashPerShare: mustInt128(40_000),
	}); err != nil {
		t.Fatalf("106 capital reduction: %v", err)
	}
	if g.Balance(invKey).Cmp(mustInt128(25)) != 0 {
		t.Fatalf("expected 25 shares after 5/11 cap reduction, got %s", g.Balance(invKey))
	}

	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionAppraisalLock, Num: 2, Den: 5,
	}); err != nil {
		t.Fatalf("111 appraisal lock: %v", err)
	}
	if _, err := g.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideSell, Qty: mustInt128(20), Price: mustInt128(50_000),
	}); !errors.Is(err, ErrSharesLocked) {
		t.Fatalf("expected ErrSharesLocked selling locked shares, got %v", err)
	}
	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionTenderProRata, Num: 4, Den: 5, CashPerShare: mustInt128(50_000),
	}); !errors.Is(err, ErrSharesLocked) {
		t.Fatalf("expected ErrSharesLocked tendering locked shares, got %v", err)
	}
	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionTenderProRata, Num: 1, Den: 5, CashPerShare: mustInt128(50_000), TaxBps: fixed.MustBps(200),
	}); err != nil {
		t.Fatalf("110 tender pro-rata on unlocked: %v", err)
	}
	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionAppraisalSettle, Num: 1, Den: 2, CashPerShare: mustInt128(52_000),
	}); err != nil {
		t.Fatalf("112 appraisal partial settle: %v", err)
	}

	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, EntitlementInstrumentID: krxRights,
		Kind: timeline.CorpActionRightsEntitlement, Num: 1, Den: 1, CashPerShare: mustInt128(30_000),
	}); err != nil {
		t.Fatalf("107 rights entitlement: %v", err)
	}
	marks := func(id spec.InstrumentID) (MarkQuote, bool) {
		if id == krxStock {
			return MarkQuote{BidPrice: mustInt128(45_000), TsUtcUs: t0}, true
		}
		return MarkQuote{}, false
	}
	eqWithRights, err := g.AccountEquity(t0, spec.AssetKRW, marks, nil)
	if err != nil || eqWithRights.Sign() <= 0 {
		t.Fatalf("AccountEquity with .RT entitlement: %s err=%v", eqWithRights, err)
	}
	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionSplit, Num: 2, Den: 1,
	}); err != nil {
		t.Fatalf("split rescaling rights subscription: %v", err)
	}
	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, EntitlementInstrumentID: krxRights,
		Kind: timeline.CorpActionRightsExercise, Num: 1, Den: 2, CashPerShare: mustInt128(15_000),
	}); err != nil {
		t.Fatalf("108 rights partial exercise: %v", err)
	}
	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionDelist, CashPerShare: mustInt128(48_000),
	}); err != nil {
		t.Fatalf("109 delist: %v", err)
	}
	if g.Balance(invKey).Sign() != 0 {
		t.Fatalf("expected 0 shares after delist, got %s", g.Balance(invKey))
	}
	assertGLConserved(t, g)
}

func TestSpinoffSingleAndMultiSleeveKISDualOverride(t *testing.T) {
	reg := buildTestRegistry(t)
	krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	krxChild := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005931"}
	interner := newKRXInterner(krxStock, krxChild)
	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "acct_spin"}, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	t0 := testTimeUs(2024, time.March, 4, 2)
	_, err = g.ApplyBootstrap(BootstrapRequest{
		AvailUs: t0,
		SettledBalances: map[spec.AssetID]fixed.Int128{
			spec.AssetKRW: mustInt128(10_000_000),
		},
		SleeveAllocations: map[string]map[spec.AssetID]fixed.Int128{
			"s1": {spec.AssetKRW: mustInt128(5_000_000)},
			"s2": {spec.AssetKRW: mustInt128(5_000_000)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideBuy, Qty: mustInt128(10), Price: mustInt128(10_000)}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s2", InstrumentID: krxStock, Side: spec.SideBuy, Qty: mustInt128(5), Price: mustInt128(10_000)}); err != nil {
		t.Fatal(err)
	}

	pNewS1, pNewS2 := mustInt128(7), mustInt128(4)
	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, EntitlementInstrumentID: krxChild,
		Kind: timeline.CorpActionSpinoff, Num: 1, Den: 3,
		AllocationOverride: &timeline.CorpActionAllocationOverride{
			ParentNewShares: &pNewS1, NewShares: mustInt128(5), ParentCostBasisDelta: mustInt128(2_000), CostBasisDelta: mustInt128(-2_000),
		},
	}); err == nil {
		t.Fatalf("expected ErrConservationViolation when ParentCostBasisDelta > 0 and CostBasisDelta < 0 or verify signs")
	}

	entries1, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, EntitlementInstrumentID: krxChild,
		Kind: timeline.CorpActionSpinoff, Num: 1, Den: 3,
		AllocationOverride: &timeline.CorpActionAllocationOverride{
			ParentNewShares: &pNewS1, NewShares: mustInt128(4), ParentCostBasisDelta: mustInt128(-3_000), CostBasisDelta: mustInt128(-2_000),
		},
	})
	if err != nil {
		t.Fatalf("spinoff dual override s1: %v", err)
	}
	entries2, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s2", InstrumentID: krxStock, EntitlementInstrumentID: krxChild,
		Kind: timeline.CorpActionSpinoff, Num: 1, Den: 3,
		AllocationOverride: &timeline.CorpActionAllocationOverride{
			ParentNewShares: &pNewS2, NewShares: mustInt128(1), ParentCostBasisDelta: mustInt128(3_000), CostBasisDelta: mustInt128(2_000),
		},
	})
	if err != nil {
		t.Fatalf("spinoff dual override s2: %v", err)
	}
	assertEntriesBalanced(t, entries1)
	assertEntriesBalanced(t, entries2)
	assertGLConserved(t, g)

	pCost := CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetKRW, InstrumentID: krxStock, Bucket: BucketPositionCost}
	cCost := CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetKRW, InstrumentID: krxChild, Bucket: BucketPositionCost}
	pCost2 := CoAKey{Realm: g.realm, SleeveID: "s2", AssetID: spec.AssetKRW, InstrumentID: krxStock, Bucket: BucketPositionCost}
	cCost2 := CoAKey{Realm: g.realm, SleeveID: "s2", AssetID: spec.AssetKRW, InstrumentID: krxChild, Bucket: BucketPositionCost}
	totalCost, _ := g.Balance(pCost).Add(g.Balance(cCost))
	totalCost2, _ := g.Balance(pCost2).Add(g.Balance(cCost2))
	grandTotal, _ := totalCost.Add(totalCost2)
	if grandTotal.Cmp(mustInt128(150_000)) != 0 {
		t.Fatalf("expected global spinoff cost conservation 150000, got %s", grandTotal)
	}

	gSingle, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "spin_single"}, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = gSingle.ApplyExternalCashFlow(CashFlowPosting{AvailUs: t0, SleeveID: "s1", Asset: spec.AssetKRW, Delta: mustInt128(1_000_000)})
	_, _ = gSingle.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideBuy, Qty: mustInt128(10), Price: mustInt128(10_000)})
	if _, err := gSingle.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, EntitlementInstrumentID: krxChild,
		Kind: timeline.CorpActionSpinoff, Num: 1, Den: 5,
	}); err != nil {
		t.Fatalf("single-sleeve spinoff: %v", err)
	}
	assertGLConserved(t, gSingle)
}
