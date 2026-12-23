package ledger

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestRedteamHardeningP0_SubUnitFreeMoneyBlocked(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.January, 5)
	subPx, _ := fixed.NewPrice(fixed.Scale - 1)
	q1Tick, _ := fixed.NewQty(1)
	zeroN, _ := fixed.NewNotional(0)

	ledZero := New(fixed.NewCash(0), AccountingFIFO)
	if err := ledZero.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "PENNY", Side: SideBuy, Qty: q1Tick, Price: subPx, Fee: zeroN, Tax: zeroN,
	}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash buying 1 tick at <1.0 with 0 cash, got %v", err)
	}
	if len(ledZero.Positions) != 0 || ledZero.Cash.Ticks() != 0 {
		t.Fatalf("expected zero state after rejected micro-buy, got cash=%d pos=%d", ledZero.Cash.Ticks(), len(ledZero.Positions))
	}

	ledFunded := New(fixed.NewCash(10_000), AccountingFIFO)
	for i := 0; i < 500; i++ {
		if err := ledFunded.ApplyFill(FillEvent{
			Date: d1, SettleDate: d1, Symbol: "PENNY", Side: SideBuy, Qty: q1Tick, Price: subPx, Fee: zeroN, Tax: zeroN,
		}); err != nil {
			t.Fatalf("funded micro-buy %d failed: %v", i, err)
		}
	}
	if ledFunded.Cash.Ticks() != 9_500 {
		t.Fatalf("expected 500 micro-buys to deduct 500 ticks via CalcNotionalCeil, got cash=%d", ledFunded.Cash.Ticks())
	}
	q500, _ := fixed.NewQty(500)
	if err := ledFunded.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "PENNY", Side: SideSell, Qty: q500, Price: subPx, Fee: zeroN, Tax: zeroN,
	}); err != nil {
		t.Fatalf("aggregated sell failed: %v", err)
	}
	if ledFunded.Cash.Ticks() > 10_000 || ledFunded.RealizedPnL.Ticks() > 0 {
		t.Fatalf("free money minted: cash=%d pnl=%d", ledFunded.Cash.Ticks(), ledFunded.RealizedPnL.Ticks())
	}
	if err := ledFunded.VerifyConservation(nil); err != nil {
		t.Fatalf("conservation failed: %v", err)
	}

	ledZeroSell := New(fixed.NewCash(10_000), AccountingFIFO)
	if err := ledZeroSell.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "PENNY", Side: SideBuy, Qty: q1Tick, Price: subPx,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledZeroSell.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "PENNY", Side: SideSell, Qty: q1Tick, Price: subPx,
	}); !errors.Is(err, ErrZeroNotional) {
		t.Fatalf("expected ErrZeroNotional on 0-proceeds micro-sell, got %v", err)
	}
}

func TestRedteamHardeningP1_RightsShortConflictsAndLockedShares(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.February, 2)
	d2 := timeline.MakeDate(2026, time.February, 3)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	initCash, _ := fixed.CashFromInt(1_000_000)

	ledEnt := New(initCash, AccountingFIFO)
	if err := ledEnt.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "AAA", Side: SideBuy, Qty: q(10), Price: p(100)}); err != nil {
		t.Fatal(err)
	}
	if err := ledEnt.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "AAA-R", Side: SideSell, Qty: q(5), Price: p(50),
		AllowShort: true, LocateID: "NSDS-1", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledEnt.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "AAA", Kind: CorpRightsEntitlement, Num: 1, Den: 1, EntitlementSymbol: "AAA-R", CashPerShare: p(50),
	}); !errors.Is(err, ErrShortCorpActionConflict) {
		t.Fatalf("expected ErrShortCorpActionConflict on rights entitlement against short entitlement symbol, got %v", err)
	}
	if err := ledEnt.VerifyConservation(map[string]fixed.Price{"AAA": p(100), "AAA-R": p(50)}); err != nil {
		t.Fatalf("conservation broken after rejected entitlement: %v", err)
	}

	ledEx := New(initCash, AccountingFIFO)
	if err := ledEx.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "AAA-R", Side: SideBuy, Qty: q(5), Price: p(10)}); err != nil {
		t.Fatal(err)
	}
	if err := ledEx.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "AAA", Side: SideSell, Qty: q(5), Price: p(100),
		AllowShort: true, LocateID: "NSDS-2", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledEx.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "AAA", Kind: CorpRightsExercise, Num: 1, Den: 1, EntitlementSymbol: "AAA-R", CashPerShare: p(50),
	}); !errors.Is(err, ErrShortCorpActionConflict) {
		t.Fatalf("expected ErrShortCorpActionConflict on rights exercise against short target symbol, got %v", err)
	}
	if err := ledEx.VerifyConservation(map[string]fixed.Price{"AAA": p(100), "AAA-R": p(10)}); err != nil {
		t.Fatalf("conservation broken after rejected exercise: %v", err)
	}

	ledLock := New(initCash, AccountingFIFO)
	if err := ledLock.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "ENT", Side: SideBuy, Qty: q(10), Price: p(10)}); err != nil {
		t.Fatal(err)
	}
	if err := ledLock.ApplyCorpAction(CorpAction{
		Date: d1, Symbol: "ENT", Market: instrument.MarketKRXKOSPI, Kind: CorpAppraisalLock, Num: 1, Den: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledLock.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "AAA", Kind: CorpRightsExercise, Num: 1, Den: 1, EntitlementSymbol: "ENT", CashPerShare: p(50),
	}); !errors.Is(err, ErrSharesLocked) {
		t.Fatalf("expected ErrSharesLocked on rights exercise of locked entitlement shares, got %v", err)
	}
	if ledLock.Positions["ENT"] == nil || ledLock.Positions["ENT"].LockedQty != q(10) {
		t.Fatalf("locked entitlement shares were mutated: %+v", ledLock.Positions["ENT"])
	}
}

func TestRedteamHardeningP1_CashSolvencyShortInsolvencyAndInterest(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.March, 2)
	d2 := timeline.MakeDate(2026, time.March, 3)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	n := func(v int64) fixed.Notional { x, _ := fixed.NotionalFromInt(v); return x }

	negNoShort := New(fixed.NewCash(1_000*fixed.Scale), AccountingFIFO)
	if err := negNoShort.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "LONG", Side: SideBuy, Qty: q(10), Price: p(100)}); err != nil {
		t.Fatal(err)
	}
	negNoShort.Cash = fixed.NewCash(-400 * fixed.Scale)
	negNoShort.RealizedPnL = fixed.NewCash(-400 * fixed.Scale)
	if err := negNoShort.VerifyConservation(map[string]fixed.Price{"LONG": p(100)}); !errors.Is(err, ErrConservationDrift) {
		t.Fatalf("expected ErrConservationDrift on negative settled cash after realized loss with zero shorts, got %v", err)
	}

	ledCover := New(fixed.NewCash(100*fixed.Scale), AccountingFIFO)
	if err := ledCover.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "S", Side: SideSell, Qty: q(1), Price: p(100),
		AllowShort: true, LocateID: "NSDS-1", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledCover.ApplyFill(FillEvent{
		Date: d2, SettleDate: d2, Symbol: "S", Side: SideBuy, Qty: q(1), Price: p(500),
	}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash on insolvent short cover, got %v", err)
	}
	if err := ledCover.VerifyConservation(map[string]fixed.Price{"S": p(500)}); err != nil {
		t.Fatalf("ledger drifted after rejected short cover: %v", err)
	}

	ledOpenFee := New(fixed.NewCash(100*fixed.Scale), AccountingFIFO)
	if err := ledOpenFee.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "S", Side: SideSell, Qty: q(1), Price: p(100), Fee: n(600),
		AllowShort: true, LocateID: "NSDS-2", MaturityDays: 90,
	}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash on short open with fee exceeding cash, got %v", err)
	}
	if len(ledOpenFee.ShortPositions) != 0 || ledOpenFee.Cash.Ticks() != 100*fixed.Scale {
		t.Fatalf("rejected short open mutated ledger: cash=%d shorts=%d", ledOpenFee.Cash.Ticks(), len(ledOpenFee.ShortPositions))
	}

	ledBorrowDiv := New(fixed.NewCash(100*fixed.Scale), AccountingFIFO)
	if err := ledBorrowDiv.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "S", Side: SideSell, Qty: q(1), Price: p(100),
		AllowShort: true, LocateID: "NSDS-3", BorrowFeeBps: fixed.NewBps(10_000), MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledBorrowDiv.AccrueShortBorrowFees(map[string]fixed.Price{"S": p(100)}, 365*5); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash on borrow fee draining cash negative, got %v", err)
	}
	if err := ledBorrowDiv.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "S", Kind: CorpCashDividend, CashPerShare: p(500),
	}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash on short div comp draining cash negative, got %v", err)
	}
	if err := ledBorrowDiv.VerifyConservation(map[string]fixed.Price{"S": p(100)}); err != nil {
		t.Fatalf("conservation failed after rejected borrow/div: %v", err)
	}

	ledCIL := New(fixed.NewCash(100*fixed.Scale), AccountingFIFO)
	if err := ledCIL.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "S", Side: SideSell, Qty: q(1), Price: p(100),
		AllowShort: true, LocateID: "NSDS-4", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledCIL.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "S", Kind: CorpSplit, Num: 1, Den: 2, CashPerShare: p(1_000),
	}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash on insolvent short split CIL wipeout, got %v", err)
	}
	if ledCIL.ShortPositions["S"] == nil || ledCIL.Cash.Ticks() != 200*fixed.Scale {
		t.Fatalf("rejected short CIL mutated ledger: cash=%d shorts=%+v", ledCIL.Cash.Ticks(), ledCIL.ShortPositions)
	}
	if err := ledCIL.VerifyConservation(map[string]fixed.Price{"S": p(500)}); err != nil {
		t.Fatalf("conservation failed after rejected short CIL: %v", err)
	}

	ledInt := New(fixed.NewCash(1_000*fixed.Scale), AccountingFIFO)
	if err := ledInt.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "S", Side: SideSell, Qty: q(10), Price: p(100),
		AllowShort: true, LocateID: "NSDS-5", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	surgeMarks := map[string]fixed.Price{"S": p(1_000)}
	if err := ledInt.AccrueIdleCashInterestWithMarks(surgeMarks, fixed.NewBps(500), 365); err != nil {
		t.Fatal(err)
	}
	if ledInt.InterestEarned.Ticks() != 0 {
		t.Fatalf("insolvent short account earned idle cash interest: %d", ledInt.InterestEarned.Ticks())
	}
	if err := ledInt.VerifyConservation(surgeMarks); err != nil {
		t.Fatalf("conservation failed after interest check: %v", err)
	}
}

func TestRedteamHardeningP2_SplitsBorrowFeesCashoutAndOverflow(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.April, 1)
	d2 := timeline.MakeDate(2026, time.April, 2)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	initCash, _ := fixed.CashFromInt(1_000_000)

	ledKRX := New(initCash, AccountingFIFO)
	if err := ledKRX.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q(1), Price: p(100)}); err != nil {
		t.Fatal(err)
	}
	if err := ledKRX.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q(1), Price: p(120)}); err != nil {
		t.Fatal(err)
	}
	if err := ledKRX.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpSplit, Num: 1, Den: 2, CashPerShare: p(220),
	}); err != nil {
		t.Fatal(err)
	}
	posKRX := ledKRX.Positions["005930"]
	if posKRX == nil || len(posKRX.Lots) != 1 || posKRX.Lots[0].Qty.Ticks()%fixed.Scale != 0 || posKRX.Lots[0].Qty != q(1) {
		t.Fatalf("KRX reverse split produced fractional FIFO lots: %+v", posKRX)
	}
	if err := ledKRX.VerifyConservation(map[string]fixed.Price{"005930": p(220)}); err != nil {
		t.Fatal(err)
	}

	ledUS := New(initCash, AccountingFIFO)
	halfShare, _ := fixed.NewQty(fixed.Scale / 2)
	if err := ledUS.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "AAPL", Side: SideBuy, Qty: halfShare, Price: p(200)}); err != nil {
		t.Fatal(err)
	}
	if err := ledUS.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "AAPL", Market: instrument.MarketUS, Kind: CorpSplit, Num: 1, Den: 1,
	}); err != nil {
		t.Fatalf("1:1 no-op split on fractional US long failed: %v", err)
	}
	if ledUS.Positions["AAPL"].Qty != halfShare {
		t.Fatalf("1:1 split mutated US fractional qty: got %d want %d", ledUS.Positions["AAPL"].Qty.Ticks(), halfShare.Ticks())
	}

	ledUSShort := New(initCash, AccountingFIFO)
	if err := ledUSShort.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "AAPL", Side: SideSell, Qty: halfShare, Price: p(200),
		AllowShort: true, LocateID: "NSDS-US", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledUSShort.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "AAPL", Market: instrument.MarketUS, Kind: CorpSplit, Num: 1, Den: 1,
	}); err != nil {
		t.Fatalf("1:1 no-op split on fractional US short failed: %v", err)
	}
	if ledUSShort.ShortPositions["AAPL"].Qty != halfShare {
		t.Fatalf("1:1 split mutated US fractional short qty: got %d", ledUSShort.ShortPositions["AAPL"].Qty.Ticks())
	}

	ledZeroMark := New(initCash, AccountingFIFO)
	if err := ledZeroMark.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "S", Side: SideSell, Qty: q(10), Price: p(100),
		AllowShort: true, LocateID: "NSDS-ZM", BorrowFeeBps: fixed.NewBps(365), MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledZeroMark.AccrueShortBorrowFees(map[string]fixed.Price{"S": {}}, 10); err != nil {
		t.Fatalf("expected 0-tick mark borrow fee to be no-op, got %v", err)
	}
	if err := ledZeroMark.AccrueShortBorrowFees(map[string]fixed.Price{}, 10); !errors.Is(err, ErrConservationDrift) {
		t.Fatalf("expected missing short mark to return ErrConservationDrift, got %v", err)
	}

	ledTender := New(initCash, AccountingFIFO)
	q1Tick, _ := fixed.NewQty(1)
	pxLow, _ := fixed.NewPrice(fixed.Scale - 1)
	if err := ledTender.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "MICRO", Side: SideBuy, Qty: q1Tick, Price: p(10)}); err != nil {
		t.Fatal(err)
	}
	if err := ledTender.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "MICRO", Market: instrument.MarketUS, Kind: CorpTenderProRata, Num: 1, Den: 1, CashPerShare: pxLow,
	}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("expected ErrInvalidAction blocking 0-cash tender confiscation, got %v", err)
	}
	if ledTender.Positions["MICRO"] == nil || ledTender.Positions["MICRO"].Qty != q1Tick {
		t.Fatalf("confiscated fractional share on rejected tender: %+v", ledTender.Positions["MICRO"])
	}

	if _, err := splitLotCostPrice(math.MaxInt64, 1); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected fixed.ErrOverflow on splitLotCostPrice overflow, got %v", err)
	}
}

func TestR2_09_BootstrappedNegativeCashPartialSellMaintainsConservation(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.January, 5)
	initCash, _ := fixed.CashFromInt(100)
	negCash, _ := fixed.CashFromInt(-50)
	q2, _ := fixed.QtyFromInt(2)
	q1, _ := fixed.QtyFromInt(1)
	p75, _ := fixed.PriceFromInt(75)
	p20, _ := fixed.PriceFromInt(20)
	fee1, _ := fixed.NotionalFromInt(1)
	zeroNot, _ := fixed.NewNotional(0)

	led := New(initCash, AccountingFIFO)
	led.Cash = negCash
	led.Positions["005930"] = &Position{
		Symbol:         "005930",
		Qty:            q2,
		CostBasisTicks: 150 * fixed.Scale,
		Lots: []TaxLot{{
			Qty:            q2,
			CostPrice:      p75,
			CostBasisTicks: 150 * fixed.Scale,
			AcquiredDate:   d1,
		}},
	}
	marks := map[string]fixed.Price{"005930": p75}
	if err := led.VerifyConservation(marks); err != nil {
		t.Fatalf("expected valid bootstrapped negative-cash ledger, got %v", err)
	}
	if err := led.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "005930", Side: SideSell,
		Qty: q1, Price: p20, Fee: fee1, Tax: zeroNot,
	}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("partial sell leaving uncovered negative cash must fail with ErrInsufficientCash, got %v", err)
	}
	if err := led.VerifyConservation(marks); err != nil {
		t.Fatalf("rejected fill must leave ledger conserving: %v", err)
	}
}
