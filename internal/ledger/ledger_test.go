package ledger

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func newKRXInterner(ids ...spec.InstrumentID) spec.InstrumentInterner {
	m := spec.NewMutableInternerFrom(nil)
	for _, id := range ids {
		m.Intern(id, spec.BoardKOSPI)
	}
	return m
}

type detRNG struct{ state uint64 }

func newDetRNG(seed uint64) *detRNG { return &detRNG{state: seed | 1} }

func (r *detRNG) next() uint64 {
	r.state += 0x9e3779b97f4a7c15
	z := r.state
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (r *detRNG) intN(n int) int { return int(r.next() % uint64(n)) }

func mustInt128(n int64) fixed.Int128 {
	v, err := fixed.Int128FromInt(n)
	if err != nil {
		panic(err)
	}
	return v
}

func mustParseInt128(s string) fixed.Int128 {
	v, err := fixed.ParseInt128(s)
	if err != nil {
		panic(err)
	}
	return v
}

func testTimeUs(year int, month time.Month, day, hour int) int64 {
	return time.Date(year, month, day, hour, 0, 0, 0, time.UTC).UnixMicro()
}

func buildTestRegistry(tb testing.TB) *spec.Registry {
	tb.Helper()
	krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	krxChild := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005931"}
	usStock := spec.InstrumentID{VenueID: spec.VenueIDUS, MarketType: spec.MarketEquity, NativeSymbol: "AAPL"}
	bnbSpot := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketSpot, NativeSymbol: "BNBUSDT"}
	btcCross := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	ethIso := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "ETHUSDT"}
	allTIFs := []spec.TimeInForce{spec.TIFGTC, spec.TIFIOC, spec.TIFFOK, spec.TIFDay}
	rollover := spec.RolloverRule{Timezone: "UTC", Hour: 0, Minute: 0}
	tick := []spec.TickBand{{MinPrice: fixed.Int128{}, TickSize: mustParseInt128("0.010000000000")}}
	effFrom := "2020-01-01T00:00:00Z"
	venues := []spec.VenueSpec{
		{
			VenueID: spec.VenueIDKRX, ProtocolClass: spec.OrderBookProtocol, SettlementCycle: spec.SettlementT2,
			DefaultFeeAsset: spec.AssetKRW, AccountBaseCurrency: spec.AssetKRW,
			ExecutionCalendar: "KRX", RolloverRule: rollover, AllowedTIFs: allTIFs,
			MaxFeedSilence: "1m", MaxFXStalenessDuration: "24h", MaxFXStalenessSessions: 1,
			MarginCollateralHaircutBps: map[spec.AssetID]fixed.Bps{spec.AssetKRW: fixed.BpsZero, spec.AssetUSD: fixed.BpsFull},
			RiskFreeRateBpsByCurrency:  map[spec.AssetID]fixed.Bps{spec.AssetKRW: fixed.MustBps(350)},
		},
		{
			VenueID: spec.VenueIDBinance, ProtocolClass: spec.OrderBookProtocol, SettlementCycle: spec.SettlementT0,
			AllowThirdPartyFeeAsset: true, AccountBaseCurrency: spec.AssetUSDT,
			ExecutionCalendar: "24x7", RolloverRule: rollover, AllowedTIFs: allTIFs,
			MaxFeedSilence: "1m", MaxFXStalenessDuration: "1h",
			MarginCollateralHaircutBps: map[spec.AssetID]fixed.Bps{spec.AssetUSDT: fixed.BpsZero, spec.AssetBNB: fixed.MustBps(500), spec.AssetUSD: fixed.BpsFull},
			RiskFreeRateBpsByCurrency:  map[spec.AssetID]fixed.Bps{spec.AssetUSDT: fixed.MustBps(400)},
		},
		{
			VenueID: spec.VenueIDUS, ProtocolClass: spec.OrderBookProtocol, SettlementCycle: spec.SettlementT1,
			DefaultFeeAsset: spec.AssetUSD, AccountBaseCurrency: spec.AssetUSD,
			ExecutionCalendar: "24x7", RolloverRule: rollover, AllowedTIFs: allTIFs,
			MaxFeedSilence: "1m", MaxFXStalenessDuration: "24h",
		},
	}
	instruments := []spec.InstrumentSpec{
		{InstrumentID: krxStock, Board: spec.BoardKOSPI, AssetClass: spec.AssetKRXEquity, UnderlyingCode: "005930", BaseCurrency: "005930"},
		{InstrumentID: krxChild, Board: spec.BoardKOSPI, AssetClass: spec.AssetKRXEquity, UnderlyingCode: "005931", BaseCurrency: "005931"},
		{InstrumentID: usStock, Board: spec.BoardUS, AssetClass: spec.AssetUSEquity, UnderlyingCode: "AAPL", AllowFractionalQty: true, BaseCurrency: "AAPL"},
		{InstrumentID: bnbSpot, Board: spec.BoardSPOT, AssetClass: spec.AssetCryptoSpotPerp, UnderlyingCode: "BNBUSDT", AllowFractionalQty: true, BaseCurrency: spec.AssetBNB},
		{InstrumentID: btcCross, Board: spec.BoardPERP, AssetClass: spec.AssetCryptoSpotPerp, UnderlyingCode: "BTCUSDT", AllowFractionalQty: true, BaseCurrency: "BTC"},
		{InstrumentID: ethIso, Board: spec.BoardPERP, AssetClass: spec.AssetCryptoSpotPerp, UnderlyingCode: "ETHUSDT", AllowFractionalQty: true, BaseCurrency: "ETH"},
	}
	tiers := []spec.MarginTier{
		{MaxNotional: mustInt128(100_000), IMRBps: fixed.MustBps(1000), MMRBps: fixed.MustBps(500), MaxLeverage: mustInt128(10)},
		{MaxNotional: mustInt128(500_000), IMRBps: fixed.MustBps(2000), MMRBps: fixed.MustBps(1000), MaintenanceAmount: mustInt128(5_000), MaxLeverage: mustInt128(5)},
	}
	listings := []spec.ListingSpec{
		{
			InstrumentID: krxStock, Board: spec.BoardKOSPI, EffectiveFrom: effFrom, TickTable: tick, LotStep: mustInt128(1),
			QuoteAsset: spec.AssetKRW, MarginAsset: spec.AssetKRW, MarginMode: spec.MarginCashOnly, SellTaxSchedule: "none",
			AllowShort: true, ShortMaturityDays: 30, ShortInitialMarginBps: fixed.MustBps(2000),
			ShortMaintenanceCollateralBps: fixed.NewSignedBps(14000), DefaultBorrowFeeBps: fixed.MustBps(200),
			DividendWithholdingTaxBps: fixed.MustBps(1540), CollateralHaircutBps: fixed.MustBps(2000),
			MaxMarkStalenessDuration: "24h", MaxMarkStalenessSessions: 1, UnderlyingReferenceCalendar: "KRX",
		},
		{
			InstrumentID: krxChild, Board: spec.BoardKOSPI, EffectiveFrom: effFrom, TickTable: tick, LotStep: mustInt128(1),
			QuoteAsset: spec.AssetKRW, MarginAsset: spec.AssetKRW, MarginMode: spec.MarginCashOnly, SellTaxSchedule: "none",
			MaxMarkStalenessDuration: "24h", MaxMarkStalenessSessions: 1, UnderlyingReferenceCalendar: "KRX",
		},
		{
			InstrumentID: usStock, Board: spec.BoardUS, EffectiveFrom: effFrom, TickTable: tick, LotStep: mustInt128(1),
			QuoteAsset: spec.AssetUSD, MarginAsset: spec.AssetUSD, MarginMode: spec.MarginCashOnly, SellTaxSchedule: "none",
			MaxMarkStalenessDuration: "24h", UnderlyingReferenceCalendar: "24x7",
		},
		{
			InstrumentID: bnbSpot, Board: spec.BoardSPOT, EffectiveFrom: effFrom, TickTable: tick, LotStep: mustParseInt128("0.001000000000"),
			QuoteAsset: spec.AssetUSDT, MarginAsset: spec.AssetUSDT, MarginMode: spec.MarginCashOnly, SellTaxSchedule: "none",
			MaxMarkStalenessDuration: "1h", UnderlyingReferenceCalendar: "24x7",
		},
		{
			InstrumentID: btcCross, Board: spec.BoardPERP, EffectiveFrom: effFrom, TickTable: tick, LotStep: mustParseInt128("0.001000000000"),
			QuoteAsset: spec.AssetUSDT, MarginAsset: spec.AssetUSDT, MarginMode: spec.MarginCross, SellTaxSchedule: "none",
			AllowShort: true, ShortMaintenanceCollateralBps: fixed.NewSignedBps(10000), MarginTiers: tiers, FundingIntervalDuration: "8h",
			MaxMarkStalenessDuration: "1h", UnderlyingReferenceCalendar: "24x7",
		},
		{
			InstrumentID: ethIso, Board: spec.BoardPERP, EffectiveFrom: effFrom, TickTable: tick, LotStep: mustParseInt128("0.001000000000"),
			QuoteAsset: spec.AssetUSDT, MarginAsset: spec.AssetUSDT, MarginMode: spec.MarginIsolated, SellTaxSchedule: "none",
			AllowShort: true, ShortMaintenanceCollateralBps: fixed.NewSignedBps(10000), MarginTiers: tiers, FundingIntervalDuration: "8h",
			MaxMarkStalenessDuration: "1h", UnderlyingReferenceCalendar: "24x7",
		},
	}
	reg, err := spec.NewRegistry(venues, instruments, listings)
	if err != nil {
		tb.Fatalf("NewRegistry: %v", err)
	}
	return reg
}

func assertGLConserved(tb testing.TB, g *GLControl) {
	tb.Helper()
	snap, err := g.Snapshot()
	if err != nil {
		tb.Fatalf("Snapshot: %v", err)
	}
	if err := validateSnapshotData(g.realm, snap); err != nil {
		tb.Fatalf("validateSnapshotData: %v", err)
	}
}

func assertEntriesBalanced(tb testing.TB, entries []JournalEntry) {
	tb.Helper()
	for _, e := range entries {
		if err := verifyEntryLines(e.Lines); err != nil {
			tb.Fatalf("entry seq %d (%s) unbalanced: %v", e.Seq, e.Kind, err)
		}
	}
}

func TestCoAKeyTextAndSnapshotJSONRoundTrip(t *testing.T) {
	reg := buildTestRegistry(t)
	krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	interner := newKRXInterner(krxStock)
	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "run_1"}, reg, interner, nil)
	if err != nil {
		t.Fatalf("NewGLControl: %v", err)
	}
	g.SetMinStalenessDuration(time.Hour)
	key := CoAKey{Realm: g.realm, SleeveID: "alpha", AssetID: spec.AssetKRW, InstrumentID: krxStock, Bucket: BucketPositionCost}
	rawText, err := key.MarshalText()
	if err != nil {
		t.Fatalf("MarshalText: %v", err)
	}
	var parsed CoAKey
	if err := parsed.UnmarshalText(rawText); err != nil {
		t.Fatalf("UnmarshalText: %v", err)
	}
	if parsed != key {
		t.Fatalf("CoAKey mismatch: got %+v want %+v", parsed, key)
	}
	badKey := CoAKey{Realm: g.realm, SleeveID: "bad|id", AssetID: spec.AssetKRW, Bucket: BucketSettledCash}
	if err := badKey.Validate(); err == nil {
		t.Fatalf("expected invalid CoAKey with pipe")
	}

	ts := testTimeUs(2024, time.March, 4, 2)
	_, err = g.ApplyBootstrap(BootstrapRequest{
		AvailUs: ts, DefaultSleeveID: "alpha",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(1_000_000)},
		Positions: []BootstrapPosition{{
			SleeveID: "alpha", InstrumentID: krxStock, SignedQty: mustInt128(10), AvgEntry: mustInt128(50_000),
		}},
	})
	if err != nil {
		t.Fatalf("ApplyBootstrap: %v", err)
	}
	snap, err := g.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	enc, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("json.Marshal snapshot: %v", err)
	}
	var dec GLSnapshot
	if err := json.Unmarshal(enc, &dec); err != nil {
		t.Fatalf("json.Unmarshal snapshot: %v", err)
	}
	if err := g.Restore(dec); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	assertGLConserved(t, g)
	if lots := g.OpenLots("alpha", krxStock); len(lots) != 1 || lots[0].Qty.Cmp(mustInt128(10)) != 0 {
		t.Fatalf("unexpected open lots after restore: %+v", lots)
	}
	if bal := g.Balance(key); bal.Cmp(mustInt128(500_000)) != 0 {
		t.Fatalf("expected 500000 cost basis, got %s", bal)
	}
}

func TestSpotBuySellTPlus2SettlementAndZeroULPRoundTrip(t *testing.T) {
	reg := buildTestRegistry(t)
	krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	interner := newKRXInterner(krxStock)
	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "acct_t2"}, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	t1 := testTimeUs(2024, time.March, 4, 2)
	_, err = g.ApplyBootstrap(BootstrapRequest{
		AvailUs: t1, DefaultSleeveID: "s1",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(10_000_000)},
	})
	if err != nil {
		t.Fatal(err)
	}
	price := mustParseInt128("10000.123456789012")
	qty := mustParseInt128("3.000000000000")
	eBuy, err := g.ApplyFill(FillPosting{
		AvailUs: t1, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideBuy, Qty: qty, Price: price,
	})
	if err != nil {
		t.Fatalf("spot buy: %v", err)
	}
	assertEntriesBalanced(t, eBuy)

	eSell, err := g.ApplyFill(FillPosting{
		AvailUs: t1, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideSell, Qty: qty, Price: price, EpisodeID: 42,
	})
	if err != nil {
		t.Fatalf("spot sell: %v", err)
	}
	assertEntriesBalanced(t, eSell)

	pnlKey := CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetKRW, InstrumentID: krxStock, Bucket: BucketRealizedPnL}
	if !g.Balance(pnlKey).IsZero() {
		t.Fatalf("expected 0 ULP round-trip PnL, got %s", g.Balance(pnlKey))
	}
	unsettledKey := CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetKRW, Bucket: BucketUnsettledCash}
	if g.Balance(unsettledKey).Sign() <= 0 {
		t.Fatalf("expected positive unsettled cash under KRX T+2")
	}
	tEarly := testTimeUs(2024, time.March, 5, 2)
	earlySettle, err := g.ApplySettlement(SettlementRequest{AvailUs: tEarly})
	if err != nil || len(earlySettle) != 0 {
		t.Fatalf("expected no matured settlements at T+1, got %v len=%d", err, len(earlySettle))
	}
	tMat := testTimeUs(2024, time.March, 6, 0)
	matSettle, err := g.ApplySettlement(SettlementRequest{AvailUs: tMat})
	if err != nil || len(matSettle) != 1 {
		t.Fatalf("expected 1 matured settlement at T+2, got %v len=%d", err, len(matSettle))
	}
	if !g.Balance(unsettledKey).IsZero() {
		t.Fatalf("expected 0 unsettled cash after maturity, got %s", g.Balance(unsettledKey))
	}
	if g.settledCash("s1", spec.AssetKRW).Cmp(mustInt128(10_000_000)) != 0 {
		t.Fatalf("expected exact 10,000,000 KRW after 0-ULP roundtrip, got %s", g.settledCash("s1", spec.AssetKRW))
	}
	assertGLConserved(t, g)
}

func TestBootstrapCrossIMSleeveAllocationsAndRollback(t *testing.T) {
	reg := buildTestRegistry(t)
	btcCross := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDBinance, Env: spec.EnvBacktest, AccountID: "acct_boot"}, reg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := testTimeUs(2024, time.March, 4, 2)
	entries, err := g.ApplyBootstrap(BootstrapRequest{
		AvailUs: ts,
		SettledBalances: map[spec.AssetID]fixed.Int128{
			spec.AssetUSDT: mustInt128(50_000),
		},
		SleeveAllocations: map[string]map[spec.AssetID]fixed.Int128{
			"perp_sleeve": {spec.AssetUSDT: mustInt128(30_000)},
		},
		Positions: []BootstrapPosition{{
			SleeveID: "perp_sleeve", InstrumentID: btcCross, SignedQty: mustInt128(1), AvgEntry: mustInt128(50_000),
			InitialMargin: mustInt128(5_000), MarginMode: spec.MarginCross,
		}},
	})
	if err != nil {
		t.Fatalf("bootstrap cross perp: %v", err)
	}
	assertEntriesBalanced(t, entries)
	assertGLConserved(t, g)
	if got := g.settledCash("SYSTEM", spec.AssetUSDT); got.Cmp(mustInt128(15_000)) != 0 {
		t.Fatalf("expected SYSTEM settled USDT 15000 (50000 - 5000 cross IM - 30000 alloc), got %s", got)
	}
	if _, err := g.ApplyBootstrap(BootstrapRequest{
		AvailUs: ts, SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetUSDT: mustInt128(-1)},
	}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash on negative bootstrap, got %v", err)
	}
}

func TestFXConversionFeesBorrowOffsetAndCashFlows(t *testing.T) {
	reg := buildTestRegistry(t)
	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDBinance, Env: spec.EnvBacktest, AccountID: "acct_fx"}, reg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := testTimeUs(2024, time.March, 4, 2)
	if _, err := g.ApplyExternalCashFlow(CashFlowPosting{
		AvailUs: ts, SleeveID: "s1", Asset: spec.AssetUSDT, Delta: mustInt128(10_000), ReasonCode: "deposit",
	}); err != nil {
		t.Fatal(err)
	}
	fxEntry, err := g.ApplyFX(FXPosting{
		AvailUs: ts, SleeveID: "s1", FromAsset: spec.AssetUSDT, ToAsset: spec.AssetBNB,
		FromAmount: mustInt128(6_000), Rate: mustParseInt128("0.002000000000"),
		FeeAsset: spec.AssetBNB, Fee: mustInt128(20),
	})
	if err == nil {
		t.Fatalf("expected ErrInsufficientCash when Fee(20 BNB) > ToAmount(12 BNB), got entry %v", fxEntry)
	}
	fxOK, err := g.ApplyFX(FXPosting{
		AvailUs: ts, SleeveID: "s1", FromAsset: spec.AssetUSDT, ToAsset: spec.AssetBNB,
		FromAmount: mustInt128(6_000), Rate: mustParseInt128("0.002000000000"),
		FeeAsset: spec.AssetBNB, Fee: mustInt128(2),
	})
	if err != nil {
		t.Fatalf("ApplyFX valid: %v", err)
	}
	assertEntriesBalanced(t, []JournalEntry{fxOK})
	if got := g.settledCash("s1", spec.AssetBNB); got.Cmp(mustInt128(10)) != 0 {
		t.Fatalf("expected 10 BNB after fee, got %s", got)
	}
	if _, err := g.ApplyExternalCashFlow(CashFlowPosting{
		AvailUs: ts, SleeveID: "s1", Asset: spec.AssetBNB, Delta: mustInt128(-5), ReasonCode: "withdraw",
	}); err != nil {
		t.Fatalf("withdraw BNB: %v", err)
	}
	if got := g.settledCash("s1", spec.AssetBNB); got.Cmp(mustInt128(5)) != 0 {
		t.Fatalf("expected 5 BNB after withdraw, got %s", got)
	}
	assertGLConserved(t, g)
}

func FuzzDoubleEntryConservation(f *testing.F) {
	f.Add(uint64(1), []byte{0, 1, 2, 3, 4, 5, 6, 7})
	f.Add(uint64(99), []byte{1, 1, 3, 4, 2, 6, 0, 5})
	f.Fuzz(func(t *testing.T, seed uint64, ops []byte) {
		reg := buildTestRegistry(t)
		krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
		interner := newKRXInterner(krxStock)
		g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "fuzz_1"}, reg, interner, nil)
		if err != nil {
			t.Fatal(err)
		}
		rng := newDetRNG(seed)
		ts := testTimeUs(2024, time.March, 4, 2)
		if _, err := g.ApplyBootstrap(BootstrapRequest{
			AvailUs: ts, DefaultSleeveID: "s1",
			SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(50_000_000)},
		}); err != nil {
			t.Fatal(err)
		}
		for i, op := range ops {
			if i > 24 {
				break
			}
			ts += int64(24 * time.Hour / time.Microsecond)
			var entries []JournalEntry
			switch op % 6 {
			case 0:
				qty := mustInt128(int64(1 + rng.intN(10)))
				px := mustInt128(int64(10_000 + rng.intN(5_000)))
				entries, _ = g.ApplyFill(FillPosting{AvailUs: ts, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideBuy, Qty: qty, Price: px, Fee: mustInt128(10)})
			case 1:
				qty := mustInt128(int64(1 + rng.intN(5)))
				px := mustInt128(int64(10_000 + rng.intN(5_000)))
				entries, _ = g.ApplyFill(FillPosting{AvailUs: ts, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideSell, Qty: qty, Price: px, Fee: mustInt128(5), Tax: mustInt128(10)})
			case 2:
				entries, _ = g.ApplySettlement(SettlementRequest{AvailUs: ts})
			case 3:
				entries, _ = g.ApplyCorpAction(CorpActionPosting{AvailUs: ts, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionCashDividend, CashPerShare: mustInt128(100)})
			case 4:
				entries, _ = g.ApplyCorpAction(CorpActionPosting{AvailUs: ts, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionSplit, Num: 2, Den: 1})
			case 5:
				if e, err := g.ApplyExternalCashFlow(CashFlowPosting{AvailUs: ts, SleeveID: "s1", Asset: spec.AssetKRW, Delta: mustInt128(10_000)}); err == nil {
					entries = []JournalEntry{e}
				}
			}
			assertEntriesBalanced(t, entries)
			assertGLConserved(t, g)
		}
	})
}

func FuzzTwoTierDoubleEntryConservation(f *testing.F) {
	f.Add(uint64(7), []byte{0, 1, 2, 3, 4, 5, 6})
	f.Add(uint64(12345), []byte{5, 0, 2, 4, 1, 3, 6})
	f.Fuzz(func(t *testing.T, seed uint64, ops []byte) {
		reg := buildTestRegistry(t)
		btcCross := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "BTCUSDT"}
		ethIso := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: "ETHUSDT"}
		g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDBinance, Env: spec.EnvBacktest, AccountID: "fuzz_2"}, reg, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		rng := newDetRNG(seed)
		ts := testTimeUs(2024, time.March, 4, 2)
		if _, err := g.ApplyBootstrap(BootstrapRequest{
			AvailUs: ts,
			SettledBalances: map[spec.AssetID]fixed.Int128{
				spec.AssetUSDT: mustInt128(200_000),
			},
			SleeveAllocations: map[string]map[spec.AssetID]fixed.Int128{
				"cross_a": {spec.AssetUSDT: mustInt128(100_000)},
				"iso_b":   {spec.AssetUSDT: mustInt128(80_000)},
			},
		}); err != nil {
			t.Fatal(err)
		}
		for i, op := range ops {
			if i > 20 {
				break
			}
			ts += int64(8 * time.Hour / time.Microsecond)
			var entries []JournalEntry
			switch op % 6 {
			case 0:
				side := spec.SideBuy
				if rng.intN(2) == 1 {
					side = spec.SideSell
				}
				entries, _ = g.ApplyFill(FillPosting{
					AvailUs: ts, SleeveID: "cross_a", InstrumentID: btcCross, Side: side,
					Qty: mustParseInt128("0.500000000000"), Price: mustInt128(50_000), Fee: mustInt128(5),
				})
			case 1:
				entries, _ = g.ApplyFill(FillPosting{
					AvailUs: ts, SleeveID: "iso_b", InstrumentID: ethIso, Side: spec.SideBuy,
					Qty: mustInt128(2), Price: mustInt128(3_000), Fee: mustInt128(2),
				})
			case 2:
				if e, err := g.ApplyFunding(FundingPosting{AvailUs: ts, SleeveID: "cross_a", InstrumentID: btcCross, MarkPrice: mustInt128(50_000), Rate: mustParseInt128("0.000100000000")}); err == nil && len(e.Lines) > 0 {
					entries = []JournalEntry{e}
				}
			case 3:
				if e, err := g.ApplyFX(FXPosting{AvailUs: ts, SleeveID: "cross_a", FromAsset: spec.AssetUSDT, ToAsset: spec.AssetBNB, FromAmount: mustInt128(300), Rate: mustParseInt128("0.002000000000")}); err == nil {
					entries = []JournalEntry{e}
				}
			case 4:
				entries, _ = g.ApplyInterest(InterestPosting{AvailUs: ts, SleeveID: "cross_a", Asset: spec.AssetUSDT})
			case 5:
				if e, err := g.ApplyIsolatedCollateral(IsolatedCollateralPosting{AvailUs: ts, SleeveID: "iso_b", InstrumentID: ethIso, Delta: mustInt128(100)}); err == nil {
					entries = []JournalEntry{e}
				}
			}
			assertEntriesBalanced(t, entries)
			assertGLConserved(t, g)
		}
	})
}
