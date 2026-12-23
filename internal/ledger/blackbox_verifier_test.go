package ledger

import (
	"errors"
	"math/rand"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestBlackboxLedgerSpecialCAAndShortCounterexamples(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.May, 4)
	d2 := timeline.MakeDate(2026, time.May, 5)
	d3 := timeline.MakeDate(2026, time.May, 6)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	n := func(v int64) fixed.Notional { x, _ := fixed.NotionalFromInt(v); return x }
	initCash, _ := fixed.CashFromInt(50_000_000)

	led := New(initCash, AccountingFIFO)
	if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q(2), Price: p(50_000)}); err != nil {
		t.Fatal(err)
	}
	if err := led.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpTenderProRata, Num: 1, Den: 3, CashPerShare: p(60_000), TaxBps: fixed.NewBps(35),
	}); err != nil {
		t.Fatal(err)
	}
	if led.Positions["005930"].Qty != q(2) || led.TaxesPaid.Ticks() != 0 || led.RealizedPnL.Ticks() != 0 {
		t.Fatalf("floor(2*1/3)=0 must be exact no-op: pos=%+v tax=%d pnl=%d", led.Positions["005930"], led.TaxesPaid.Ticks(), led.RealizedPnL.Ticks())
	}
	for _, badTax := range []int64{-1, 10_001} {
		if err := led.ApplyCorpAction(CorpAction{
			Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpTenderProRata, Num: 1, Den: 2, CashPerShare: p(60_000), TaxBps: fixed.NewBps(badTax),
		}); !errors.Is(err, ErrInvalidAction) {
			t.Fatalf("expected ErrInvalidAction for TaxBps=%d, got %v", badTax, err)
		}
	}
	for _, bad := range []CorpAction{
		{Date: d2, Symbol: "005930", Kind: CorpSplit, Num: 2, Den: 1, TaxBps: fixed.NewBps(10)},
		{Date: d2, Symbol: "005930", Kind: CorpCashDividend, CashPerShare: p(100), Num: 1},
		{Date: d2, Symbol: "005930", Kind: CorpDelist, CashPerShare: p(100), TaxBps: fixed.NewBps(10)},
	} {
		if err := led.ApplyCorpAction(bad); !errors.Is(err, ErrInvalidAction) {
			t.Fatalf("expected ErrInvalidAction for malformed unused field %+v, got %v", bad, err)
		}
	}

	ledShortSplit := New(initCash, AccountingFIFO)
	if err := ledShortSplit.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "000660", Side: SideSell, Qty: q(1), Price: p(100_000),
		AllowShort: true, LocateID: "NSDS-1", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledShortSplit.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "000660", Side: SideSell, Qty: q(2), Price: p(110_000),
		AllowShort: true, LocateID: "NSDS-1", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	origShortBasis := ledShortSplit.ShortPositions["000660"].ProceedsBasisTicks
	if err := ledShortSplit.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "000660", Market: instrument.MarketKRXKOSPI, Kind: CorpSplit, Num: 1, Den: 3,
	}); err != nil {
		t.Fatal(err)
	}
	if ledShortSplit.RealizedPnL.Ticks() != 0 {
		t.Fatalf("1:3 reverse short split must not realize phantom CIL PnL, got %d", ledShortSplit.RealizedPnL.Ticks())
	}
	if ledShortSplit.ShortPositions["000660"].Qty != q(1) || ledShortSplit.ShortPositions["000660"].ProceedsBasisTicks != origShortBasis {
		t.Fatalf("short split lost basis: %+v want basis=%d", ledShortSplit.ShortPositions["000660"], origShortBasis)
	}
	marks := map[string]fixed.Price{"000660": p(320_000)}
	if err := ledShortSplit.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation failed after short reverse split: %v", err)
	}
	if err := ledShortSplit.AccrueShortBorrowFees(map[string]fixed.Price{}, 1); !errors.Is(err, ErrConservationDrift) {
		t.Fatalf("expected ErrConservationDrift on missing short mark for borrow fee, got %v", err)
	}

	ledMix := New(initCash, AccountingFIFO)
	if err := ledMix.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "035420", Side: SideBuy, Qty: q(5), Price: p(100_000)}); err != nil {
		t.Fatal(err)
	}
	if err := ledMix.ApplyFill(FillEvent{
		Date: d2, SettleDate: d3, Symbol: "035420", Side: SideSell, Qty: q(10), Price: p(100_000), Fee: n(100), Tax: n(200),
		AllowShort: true, LocateID: "NSDS-M", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	pending, err := ledMix.PendingCash()
	if err != nil {
		t.Fatal(err)
	}
	if pending.Ticks() != 499_850*fixed.Scale {
		t.Fatalf("mixed sell must settle only long leg (500k - 150) into T+2 Pending, got %d", pending.Ticks())
	}
	freeBefore := ledMix.Cash.Ticks() - ledMix.ShortPositions["035420"].ProceedsBasisTicks
	if err := ledMix.AccrueIdleCashInterest(fixed.NewBps(365), 10); err != nil {
		t.Fatal(err)
	}
	wantInt, _ := fixed.MulDivFloor(freeBefore, 365*10, fixed.BpsDenom*365)
	if ledMix.InterestEarned.Ticks() != wantInt {
		t.Fatalf("mixed sell idle interest double-subtracted short proceeds: got %d want %d", ledMix.InterestEarned.Ticks(), wantInt)
	}
	if err := ledMix.VerifyConservation(map[string]fixed.Price{"035420": p(102_000)}); err != nil {
		t.Fatalf("mixed sell conservation failed: %v", err)
	}
}

func TestBlackboxLedgerRandomizedProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(20261222))
	syms := []string{"005930", "000660", "035420"}
	baseDate := timeline.MakeDate(2026, time.January, 2)
	for _, mode := range []LotAccounting{AccountingFIFO, AccountingAvgCost} {
		initCash, _ := fixed.CashFromInt(500_000_000)
		led := New(initCash, mode)
		marks := map[string]fixed.Price{}
		for _, s := range syms {
			marks[s], _ = fixed.PriceFromInt(50_000)
		}
		for step := 0; step < 500; step++ {
			d := baseDate.AddDays(step / 5)
			sym := syms[rng.Intn(len(syms))]
			pxVal := int64(20_000 + rng.Intn(80_000))
			px, _ := fixed.PriceFromInt(pxVal)
			marks[sym] = px
			qty, _ := fixed.QtyFromInt(int64(1 + rng.Intn(20)))
			fee, _ := fixed.NotionalFromInt(int64(rng.Intn(50)))
			tax, _ := fixed.NotionalFromInt(int64(rng.Intn(100)))
			switch rng.Intn(10) {
			case 0, 1, 2:
				_ = led.ApplyFill(FillEvent{Date: d, SettleDate: d, Symbol: sym, Side: SideBuy, Qty: qty, Price: px, Fee: fee})
			case 3, 4:
				_ = led.ApplyFill(FillEvent{
					Date: d, SettleDate: d.AddDays(rng.Intn(3)), Symbol: sym, Side: SideSell, Qty: qty, Price: px, Fee: fee, Tax: tax,
					AllowShort: rng.Intn(2) == 0, LocateID: "NSDS-FUZZ", BorrowFeeBps: fixed.NewBps(int64(rng.Intn(500))), MaturityDays: 1 + rng.Intn(120),
				})
			case 5:
				_ = led.ApplyCorpAction(CorpAction{Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI, Kind: CorpTenderProRata, Num: int64(1 + rng.Intn(3)), Den: int64(3 + rng.Intn(3)), CashPerShare: px, TaxBps: fixed.NewBps(int64(rng.Intn(100)))})
			case 6:
				_ = led.ApplyCorpAction(CorpAction{Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI, Kind: CorpAppraisalLock, Num: 1, Den: 2})
			case 7:
				_ = led.ApplyCorpAction(CorpAction{Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI, Kind: CorpAppraisalSettle, CashPerShare: px, TaxBps: fixed.NewBps(35)})
			case 8:
				child := sym + "S"
				marks[child] = px
				_ = led.ApplyCorpAction(CorpAction{Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI, Kind: CorpSpinOff, Num: 1, Den: 3, EntitlementSymbol: child})
			case 9:
				_ = led.SettlePending(d)
				_ = led.AccrueIdleCashInterest(fixed.NewBps(300), 1)
				_ = led.AccrueShortBorrowFees(marks, 1)
			}
			if err := led.VerifyConservation(marks); err != nil {
				t.Fatalf("mode=%d step=%d conservation violated: %v", mode, step, err)
			}
		}
	}
}

func FuzzBlackboxLedgerCorpActionsAndShorts(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12})
	f.Add([]byte{3, 3, 5, 6, 7, 8, 9, 1, 2, 4, 0, 9})
	f.Fuzz(func(t *testing.T, ops []byte) {
		initCash, _ := fixed.CashFromInt(100_000_000)
		led := New(initCash, AccountingFIFO)
		base := timeline.MakeDate(2026, time.January, 2)
		px, _ := fixed.PriceFromInt(50_000)
		marks := map[string]fixed.Price{"A": px, "B": px, "AS": px}
		for i, b := range ops {
			d := base.AddDays(i)
			sym := "A"
			if b&0x10 != 0 {
				sym = "B"
			}
			q, _ := fixed.QtyFromInt(int64(1 + (b & 0x07)))
			fee, _ := fixed.NotionalFromInt(int64(b & 0x0f))
			switch b % 9 {
			case 0:
				_ = led.ApplyFill(FillEvent{Date: d, SettleDate: d, Symbol: sym, Side: SideBuy, Qty: q, Price: px, Fee: fee})
			case 1:
				_ = led.ApplyFill(FillEvent{Date: d, SettleDate: d.AddDays(int(b % 3)), Symbol: sym, Side: SideSell, Qty: q, Price: px, Fee: fee, AllowShort: b&0x20 != 0, LocateID: "NSDS-F", BorrowFeeBps: fixed.NewBps(250), MaturityDays: 30})
			case 2:
				divPx, _ := fixed.PriceFromInt(100)
				_ = led.ApplyCorpAction(CorpAction{Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI, Kind: CorpCashDividend, CashPerShare: divPx})
			case 3:
				_ = led.ApplyCorpAction(CorpAction{Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI, Kind: CorpSplit, Num: 1, Den: 2, CashPerShare: px})
			case 4:
				_ = led.ApplyCorpAction(CorpAction{Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI, Kind: CorpTenderProRata, Num: 1, Den: 2, CashPerShare: px, TaxBps: fixed.NewBps(35)})
			case 5:
				_ = led.ApplyCorpAction(CorpAction{Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI, Kind: CorpAppraisalLock, Num: 1, Den: 2})
			case 6:
				_ = led.ApplyCorpAction(CorpAction{Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI, Kind: CorpAppraisalSettle, CashPerShare: px, TaxBps: fixed.NewBps(35)})
			case 7:
				_ = led.ApplyCorpAction(CorpAction{Date: d, Symbol: "A", Market: instrument.MarketKRXKOSPI, Kind: CorpSpinOff, Num: 1, Den: 3, EntitlementSymbol: "AS"})
			case 8:
				_ = led.SettlePending(d)
				_ = led.AccrueIdleCashInterest(fixed.NewBps(300), 1)
				_ = led.AccrueShortBorrowFees(marks, 1)
			}
			if err := led.VerifyConservation(marks); err != nil {
				t.Fatalf("op[%d]=%d conservation violated: %v", i, b, err)
			}
		}
	})
}
