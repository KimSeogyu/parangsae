package ledger

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestEquityModesFXFallbackStalenessAndInterestEncumbrance(t *testing.T) {
	reg := buildTestRegistry(t)
	bnbSpot := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BNBUSDT"}
	ethIso := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "ETHUSDT"}
	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDBinance, Env: spec.EnvBacktest, AccountID: "acct_bb1"}, reg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t0 := testTimeUs(2024, time.March, 4, 2)
	_, err = g.ApplyBootstrap(BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "s1",
		SettledBalances: map[spec.AssetID]fixed.Int128{
			spec.AssetUSDT: mustInt128(10_000),
			spec.AssetBNB:  mustInt128(2),
			spec.AssetUSD:  mustInt128(1_000),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: ethIso, Side: spec.SideBuy,
		Qty: mustInt128(1), Price: mustInt128(3_000), Fee: mustInt128(3),
	}); err != nil {
		t.Fatal(err)
	}

	marks := func(id spec.InstrumentID) (MarkQuote, bool) {
		switch id {
		case bnbSpot:
			return MarkQuote{BidPrice: mustInt128(500), Price: mustInt128(500), TsUtcUs: t0}, true
		case ethIso:
			return MarkQuote{Price: mustInt128(3_200), TsUtcUs: t0}, true
		default:
			return MarkQuote{}, false
		}
	}
	fx := func(from, to spec.AssetID) (fixed.Int128, int64, bool) {
		if from == spec.AssetUSDT && to == spec.AssetUSD {
			return fixed.ScaleInt128, t0, true
		}
		return fixed.Int128{}, 0, false
	}

	acctEq, err := g.AccountEquity(t0, spec.AssetUSDT, marks, fx)
	if err != nil {
		t.Fatalf("AccountEquity: %v", err)
	}
	crossAcctEq, err := g.CrossAccountEquity(t0, spec.AssetUSDT, marks, fx)
	if err != nil {
		t.Fatalf("CrossAccountEquity: %v", err)
	}
	crossEq, err := g.CrossEquity(t0, spec.AssetUSDT, marks, fx)
	if err != nil {
		t.Fatalf("CrossEquity: %v", err)
	}
	if acctEq.Cmp(crossAcctEq) <= 0 || crossAcctEq.Cmp(crossEq) < 0 {
		t.Fatalf("expected AccountEquity (%s) > CrossAccountEquity (%s) >= CrossEquity (%s)", acctEq, crossAcctEq, crossEq)
	}

	tStale := t0 + int64(2*time.Hour/time.Microsecond)
	if _, err := g.CrossEquity(tStale, spec.AssetUSDT, marks, fx); !errors.Is(err, ErrStaleFX) && !errors.Is(err, ErrStaleMark) {
		t.Fatalf("expected ErrStaleFX or ErrStaleMark at +2h, got %v", err)
	}

	g.SetMinStalenessDuration(3 * time.Hour)
	if _, err := g.CrossEquity(tStale, spec.AssetUSDT, marks, fx); err != nil {
		t.Fatalf("expected enlarged minStalenessDuration to pass at +2h, got %v", err)
	}
}

func TestInterestAccrualWithShortAndCrossDeficitEncumbrance(t *testing.T) {
	reg := buildTestRegistry(t)
	krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	interner := newKRXInterner(krxStock)
	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "acct_int"}, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	t0 := testTimeUs(2024, time.March, 4, 2)
	_, err = g.ApplyBootstrap(BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "s1",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(2_000_000)},
		Positions: []BootstrapPosition{{
			SleeveID: "s1", InstrumentID: krxStock, SignedQty: mustInt128(-50), AvgEntry: mustInt128(10_000),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.balances[CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetUSD, Bucket: BucketSettledCash}] = mustInt128(-100)
	g.balances[CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetUSD, Bucket: BucketPaidInCapital}] = mustInt128(-100)

	t1 := testTimeUs(2024, time.March, 14, 2)
	marks := func(id spec.InstrumentID) (MarkQuote, bool) {
		if id == krxStock {
			return MarkQuote{AskPrice: mustInt128(10_000), TsUtcUs: t1}, true
		}
		return MarkQuote{}, false
	}
	fx := func(from, to spec.AssetID) (fixed.Int128, int64, bool) {
		if from == spec.AssetUSD && to == spec.AssetKRW {
			return mustInt128(1_300), t1, true
		}
		return fixed.Int128{}, 0, false
	}
	intEntries, err := g.ApplyInterest(InterestPosting{AvailUs: t1, SleeveID: "s1", Asset: spec.AssetKRW, Marks: marks, FX: fx})
	if err != nil || len(intEntries) != 1 {
		t.Fatalf("ApplyInterest with encumbrance: %v len=%d", err, len(intEntries))
	}
	ovr := mustInt128(500)
	ovrEntries, err := g.ApplyInterest(InterestPosting{AvailUs: t1, SleeveID: "s1", Asset: spec.AssetKRW, SettledOverride: &ovr})
	if err != nil || len(ovrEntries) != 1 {
		t.Fatalf("ApplyInterest override: %v", err)
	}
	assertGLConserved(t, g)
}

func TestBlackboxLedgerRandomizedProperty(t *testing.T) {
	reg := buildTestRegistry(t)
	krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	interner := newKRXInterner(krxStock)
	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "bb_rand"}, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := testTimeUs(2024, time.March, 4, 2)
	_, _ = g.ApplyBootstrap(BootstrapRequest{
		AvailUs: ts, DefaultSleeveID: "s1",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(20_000_000)},
	})
	rng := newDetRNG(20261225)
	for range 120 {
		ts += int64(24 * time.Hour / time.Microsecond)
		var entries []JournalEntry
		switch rng.intN(5) {
		case 0:
			entries, _ = g.ApplyFill(FillPosting{
				AvailUs: ts, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideBuy,
				Qty: mustInt128(int64(1 + rng.intN(5))), Price: mustInt128(int64(10_000 + rng.intN(2_000))),
			})
		case 1:
			entries, _ = g.ApplyFill(FillPosting{
				AvailUs: ts, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideSell,
				Qty: mustInt128(int64(1 + rng.intN(3))), Price: mustInt128(int64(10_000 + rng.intN(2_000))),
			})
		case 2:
			entries, _ = g.ApplySettlement(SettlementRequest{AvailUs: ts})
		case 3:
			entries, _ = g.ApplyCorpAction(CorpActionPosting{
				AvailUs: ts, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionCashDividend, CashPerShare: mustInt128(200),
			})
		case 4:
			entries, _ = g.ApplyCorpAction(CorpActionPosting{
				AvailUs: ts, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionAppraisalLock, Num: 1, Den: 4,
			})
		}
		assertEntriesBalanced(t, entries)
		assertGLConserved(t, g)
	}
}
