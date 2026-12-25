package ledger

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func TestPerpTieredMarginFlipFundingIsolatedAndLiquidation(t *testing.T) {
	reg := buildTestRegistry(t)
	btcCross := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	ethIso := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "ETHUSDT"}

	t0 := testTimeUs(2024, time.March, 4, 2)
	tier2Listing, err := reg.ListingAt(btcCross, "", t0)
	if err != nil {
		t.Fatal(err)
	}
	im2, err := defaultMarginRule{}.InitialMargin(spec.MarginContext{
		Listing: tier2Listing, MarginMode: spec.MarginCross, PositionQty: mustInt128(4), MarkPrice: mustInt128(50_000),
	})
	if err != nil || im2.Cmp(mustInt128(40_000)) != 0 {
		t.Fatalf("expected Tier 2 cross IM 40000 on 200000 notional, got %s err=%v", im2, err)
	}
	mm2, err := defaultMarginRule{}.MaintenanceMargin(spec.MarginContext{
		Listing: tier2Listing, MarginMode: spec.MarginCross, PositionQty: mustInt128(4), MarkPrice: mustInt128(50_000),
	})
	if err != nil || mm2.Cmp(mustInt128(15_000)) != 0 {
		t.Fatalf("expected Tier 2 MM 15000 (10%%*200000 - 5000), got %s err=%v", mm2, err)
	}

	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDBinance, Env: spec.EnvBacktest, AccountID: "acct_perp"}, reg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = g.ApplyExternalCashFlow(CashFlowPosting{AvailUs: t0, SleeveID: "s1", Asset: spec.AssetUSDT, Delta: mustInt128(100_000)})

	eOpen, err := g.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: btcCross, Side: spec.SideBuy, Qty: mustInt128(1), Price: mustInt128(50_000), Fee: mustInt128(25),
	})
	if err != nil || len(eOpen) != 1 {
		t.Fatalf("perp cross open: %v", err)
	}
	fEntry, err := g.ApplyFunding(FundingPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: btcCross, MarkPrice: mustInt128(50_000), Rate: mustParseInt128("0.000100000000"),
	})
	if err != nil || len(fEntry.Lines) == 0 {
		t.Fatalf("ApplyFunding cross: %v", err)
	}
	eFlip, err := g.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: btcCross, Side: spec.SideSell, Qty: mustInt128(2), Price: mustInt128(52_000), Fee: mustInt128(50),
	})
	if err != nil || len(eFlip) != 2 {
		t.Fatalf("expected 2-leg perp zero-cross flip, got len=%d err=%v", len(eFlip), err)
	}
	assertEntriesBalanced(t, eFlip)

	if _, err := g.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideBuy, Qty: mustInt128(10), Price: mustInt128(3_000), Fee: mustInt128(10),
	}); err != nil {
		t.Fatalf("isolated perp open: %v", err)
	}
	if _, err := g.ApplyIsolatedCollateral(IsolatedCollateralPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Delta: mustInt128(500),
	}); err != nil {
		t.Fatalf("add isolated collateral: %v", err)
	}
	if _, err := g.ApplyIsolatedCollateral(IsolatedCollateralPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Delta: mustInt128(-200),
	}); err != nil {
		t.Fatalf("remove isolated collateral: %v", err)
	}
	ovrFund := mustInt128(15)
	if _, err := g.ApplyFunding(FundingPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, SettledOverride: &ovrFund,
	}); err != nil {
		t.Fatalf("isolated funding override: %v", err)
	}
	if _, err := g.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideSell, Qty: mustInt128(4), Price: mustInt128(3_100), Fee: mustInt128(5),
	}); err != nil {
		t.Fatalf("isolated partial close: %v", err)
	}

	liqPartial, err := g.ApplyLiquidation(LiquidationPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, CloseQty: mustInt128(3), ExecPrice: mustInt128(2_500), MarkPrice: mustInt128(2_500), Fee: mustInt128(5),
	})
	if err != nil {
		t.Fatalf("isolated partial liq: %v", err)
	}
	assertEntriesBalanced(t, []JournalEntry{liqPartial})

	liqFull, err := g.ApplyLiquidation(LiquidationPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, CloseQty: mustInt128(3), ExecPrice: mustInt128(100), MarkPrice: mustInt128(100), Fee: mustInt128(5),
	})
	if err != nil {
		t.Fatalf("isolated full bankruptcy liq in backtest: %v", err)
	}
	assertEntriesBalanced(t, []JournalEntry{liqFull})

	liqCross, err := g.ApplyLiquidation(LiquidationPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: btcCross, CloseQty: mustInt128(1), ExecPrice: mustInt128(55_000), Fee: mustInt128(10),
	})
	if err != nil {
		t.Fatalf("cross liq: %v", err)
	}
	assertEntriesBalanced(t, []JournalEntry{liqCross})

	insEntry, err := g.ApplyInsuranceClearance(InsuranceClearancePosting{
		AvailUs: t0, SleeveID: "s1", Asset: spec.AssetUSDT, Amount: mustInt128(50),
	})
	if err != nil {
		t.Fatalf("ApplyInsuranceClearance: %v", err)
	}
	assertEntriesBalanced(t, []JournalEntry{insEntry})
	assertGLConserved(t, g)
}

func TestKRXShortLiquidationAndProductionSpecMarketsLoad(t *testing.T) {
	reg, err := spec.LoadRegistry("../../spec/markets")
	if err != nil {
		t.Fatalf("LoadRegistry ../../spec/markets: %v", err)
	}
	gLive, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDBinance, Env: spec.EnvLive, AccountID: "prod_reg"}, reg, nil, nil)
	if err != nil {
		t.Fatalf("NewGLControl with repo spec/markets: %v", err)
	}
	ethIso := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "ETHUSDT"}
	t0 := testTimeUs(2025, time.March, 4, 2)
	_, _ = gLive.ApplyExternalCashFlow(CashFlowPosting{AvailUs: t0, SleeveID: "s1", Asset: spec.AssetUSDT, Delta: mustInt128(5_000)})
	if l, err := reg.ListingAt(ethIso, "", t0); err == nil && l.MarginMode == spec.MarginIsolated {
		_, _ = gLive.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideBuy, Qty: mustInt128(1), Price: mustInt128(3_000)})
		if e, err := gLive.ApplyLiquidation(LiquidationPosting{
			AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, CloseQty: mustInt128(1), ExecPrice: mustInt128(100),
		}); err != nil {
			t.Fatalf("expected non-backtest isolated deficit fallback with insurance_credit=0 to succeed, got %v", err)
		} else {
			assertEntriesBalanced(t, []JournalEntry{e})
		}
	}

	testReg := buildTestRegistry(t)
	krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	interner := newKRXInterner(krxStock)
	gKRX, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "krx_liq"}, testReg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = gKRX.ApplyBootstrap(BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "s1",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(1_000_000)},
		Positions: []BootstrapPosition{{
			SleeveID: "s1", InstrumentID: krxStock, SignedQty: mustInt128(-10), AvgEntry: mustInt128(10_000),
		}},
	})
	if e, err := gKRX.ApplyLiquidation(LiquidationPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, CloseQty: mustInt128(10), ExecPrice: mustInt128(12_000), Fee: mustInt128(50),
	}); err != nil {
		t.Fatalf("KRX short liquidation: %v", err)
	} else {
		assertEntriesBalanced(t, []JournalEntry{e})
	}
	assertGLConserved(t, gKRX)
}

func TestIsolatedMarginFullBankruptcyAndPartialCloseSpecs(t *testing.T) {
	reg := buildTestRegistry(t)
	ethIso := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "ETHUSDT"}
	t0 := testTimeUs(2024, time.March, 4, 2)
	lockedKey := func(g *GLControl) CoAKey {
		return CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetUSDT, InstrumentID: ethIso, Bucket: BucketLockedCollateral}
	}
	liqKey := func(g *GLControl) CoAKey {
		return CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetUSDT, InstrumentID: ethIso, Bucket: BucketLiquidationAdjustment}
	}

	for _, env := range []spec.Env{spec.EnvBacktest, spec.EnvLive} {
		g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDBinance, Env: env, AccountID: "acct_gap"}, reg, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = g.ApplyExternalCashFlow(CashFlowPosting{AvailUs: t0, SleeveID: "s1", Asset: spec.AssetUSDT, Delta: mustInt128(5_000)})
		_, _ = g.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideBuy, Qty: mustInt128(1), Price: mustInt128(3_000)})
		cashBefore := g.settledCash("s1", spec.AssetUSDT)
		eClose, err := g.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideSell, Qty: mustInt128(1), Price: mustInt128(100), Fee: mustInt128(5)})
		if err != nil {
			t.Fatalf("full gap bankruptcy ApplyFill in env %s failed: %v", env, err)
		}
		assertEntriesBalanced(t, eClose)
		assertGLConserved(t, g)
		if !g.Balance(lockedKey(g)).IsZero() || g.settledCash("s1", spec.AssetUSDT).Cmp(cashBefore) != 0 {
			t.Fatalf("expected 0 locked and 0 cash release on gap close in env %s", env)
		}
		if g.Balance(liqKey(g)).Cmp(mustNeg(mustInt128(2_605))) != 0 {
			t.Fatalf("expected LiquidationAdjustment credit -2605, got %s", g.Balance(liqKey(g)))
		}
	}

	gBT, _ := NewGLControl(spec.Realm{VenueID: spec.VenueIDBinance, Env: spec.EnvBacktest, AccountID: "acct_bt"}, reg, nil, nil)
	_, _ = gBT.ApplyExternalCashFlow(CashFlowPosting{AvailUs: t0, SleeveID: "s1", Asset: spec.AssetUSDT, Delta: mustInt128(5_000)})
	_, _ = gBT.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideBuy, Qty: mustInt128(1), Price: mustInt128(3_000)})
	if _, err := gBT.ApplyLiquidation(LiquidationPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, CloseQty: mustInt128(1), ExecPrice: mustInt128(100), InsuranceCredit: mustInt128(10)}); err == nil {
		t.Fatalf("expected error on non-zero InsuranceCredit in EnvBacktest")
	}

	runLiveLiq := func(acct string, insCredit, wantCashDelta, wantDust fixed.Int128) {
		g, _ := NewGLControl(spec.Realm{VenueID: spec.VenueIDBinance, Env: spec.EnvLive, AccountID: acct}, reg, nil, nil)
		_, _ = g.ApplyExternalCashFlow(CashFlowPosting{AvailUs: t0, SleeveID: "s1", Asset: spec.AssetUSDT, Delta: mustInt128(5_000)})
		_, _ = g.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideBuy, Qty: mustInt128(1), Price: mustInt128(3_000)})
		cashBefore := g.settledCash("s1", spec.AssetUSDT)
		e, err := g.ApplyLiquidation(LiquidationPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, CloseQty: mustInt128(1), ExecPrice: mustInt128(100), InsuranceCredit: insCredit})
		if err != nil {
			t.Fatalf("%s ApplyLiquidation failed: %v", acct, err)
		}
		assertEntriesBalanced(t, []JournalEntry{e})
		assertGLConserved(t, g)
		if !g.Balance(lockedKey(g)).IsZero() {
			t.Fatalf("%s expected LockedCollateral == 0, got %s", acct, g.Balance(lockedKey(g)))
		}
		gotDelta, _ := g.settledCash("s1", spec.AssetUSDT).Sub(cashBefore)
		if gotDelta.Cmp(wantCashDelta) != 0 {
			t.Fatalf("%s cash delta got %s want %s", acct, gotDelta, wantCashDelta)
		}
		dustKey := CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetUSDT, InstrumentID: ethIso, Bucket: BucketRoundingDust}
		if g.Balance(dustKey).Cmp(wantDust) != 0 {
			t.Fatalf("%s dust got %s want %s", acct, g.Balance(dustKey), wantDust)
		}
	}
	runLiveLiq("ins_exact", mustInt128(2_600), fixed.Int128{}, fixed.Int128{})
	insPlus1, _ := mustInt128(2_600).Add(fixed.Int128FromRaw(1))
	runLiveLiq("ins_dust_pos", insPlus1, fixed.Int128{}, fixed.Int128FromRaw(-1))
	insMinus1, _ := mustInt128(2_600).Sub(fixed.Int128FromRaw(1))
	runLiveLiq("ins_dust_neg", insMinus1, fixed.Int128{}, fixed.Int128FromRaw(1))
	runLiveLiq("ins_under", mustInt128(1_000), fixed.Int128{}, fixed.Int128{})
	runLiveLiq("ins_over", mustInt128(2_700), mustInt128(100), fixed.Int128{})
	runLiveLiq("ins_fallback", fixed.Int128{}, fixed.Int128{}, fixed.Int128{})

	gPart, _ := NewGLControl(spec.Realm{VenueID: spec.VenueIDBinance, Env: spec.EnvPaper, AccountID: "acct_part"}, reg, nil, nil)
	_, _ = gPart.ApplyExternalCashFlow(CashFlowPosting{AvailUs: t0, SleeveID: "s1", Asset: spec.AssetUSDT, Delta: mustInt128(5_000)})
	_, _ = gPart.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideBuy, Qty: mustInt128(2), Price: mustInt128(3_000)})
	_, _ = gPart.ApplyIsolatedCollateral(IsolatedCollateralPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Delta: mustInt128(200)})
	cashBeforeLoss := gPart.settledCash("s1", spec.AssetUSDT)
	if _, err := gPart.ApplyLiquidation(LiquidationPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, CloseQty: mustInt128(1), ExecPrice: mustInt128(2_800), MarkPrice: mustInt128(2_600),
	}); err != nil {
		t.Fatalf("partial liq with loss pad failed: %v", err)
	}
	if gPart.settledCash("s1", spec.AssetUSDT).Cmp(cashBeforeLoss) != 0 {
		t.Fatalf("expected cashRelease=0 when postLocked (600) < remIM(260)+lossPad(400)=660, cash changed!")
	}
	if _, err := gPart.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideSell, Qty: mustParseInt128("0.500000000000"), Price: mustInt128(1_400), MarkPrice: mustInt128(1_400),
	}); err != nil {
		t.Fatalf("losing partial fill creating temporary negative LockedCollateral should succeed with 0 cashRelease: %v", err)
	}
	if gPart.Balance(lockedKey(gPart)).Cmp(mustInt128(-200)) != 0 {
		t.Fatalf("expected temporary negative LockedCollateral -200 during losing partial close, got %s", gPart.Balance(lockedKey(gPart)))
	}

	gTarget, _ := NewGLControl(spec.Realm{VenueID: spec.VenueIDBinance, Env: spec.EnvLive, AccountID: "acct_tgt"}, reg, nil, nil)
	_, _ = gTarget.ApplyExternalCashFlow(CashFlowPosting{AvailUs: t0, SleeveID: "s1", Asset: spec.AssetUSDT, Delta: mustInt128(1_000)})
	_, _ = gTarget.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideBuy, Qty: mustInt128(2), Price: mustInt128(3_000)})
	targetHigh := mustInt128(800)
	if _, err := gTarget.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideSell, Qty: mustInt128(1), Price: mustInt128(3_000), PostFillIsolatedLocked: &targetHigh,
	}); err != nil {
		t.Fatalf("partial fill pulling positive cashTransferDelta failed: %v", err)
	}
	if gTarget.Balance(lockedKey(gTarget)).Cmp(mustInt128(800)) != 0 || gTarget.settledCash("s1", spec.AssetUSDT).Cmp(mustInt128(200)) != 0 {
		t.Fatalf("expected locked=800 cash=200 after pulling delta 200, got locked=%s cash=%s", gTarget.Balance(lockedKey(gTarget)), gTarget.settledCash("s1", spec.AssetUSDT))
	}
	targetTooHigh := mustInt128(2_000)
	if _, err := gTarget.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideSell, Qty: mustParseInt128("0.500000000000"), Price: mustInt128(3_000), PostFillIsolatedLocked: &targetTooHigh,
	}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash when PostFillIsolatedLocked delta exceeds settledCash, got %v", err)
	}
	assertGLConserved(t, gTarget)
}
