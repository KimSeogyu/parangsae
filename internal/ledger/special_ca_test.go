package ledger

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestSpecialCorpActionsZeroTickConservation(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.May, 1)
	d2 := timeline.MakeDate(2026, time.May, 2)
	d3 := timeline.MakeDate(2026, time.May, 3)
	initCash, _ := fixed.CashFromInt(50_000_000)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	n := func(v int64) fixed.Notional { x, _ := fixed.NotionalFromInt(v); return x }

	for _, mode := range []LotAccounting{AccountingFIFO, AccountingAvgCost} {
		led := New(initCash, mode)
		if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q(7), Price: p(50_000), Fee: n(100)}); err != nil {
			t.Fatal(err)
		}
		if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q(3), Price: p(53_333), Fee: n(100)}); err != nil {
			t.Fatal(err)
		}
		origBasis := led.Positions["005930"].CostBasisTicks
		if err := led.ApplyCorpAction(CorpAction{
			Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpSpinOff, Num: 1, Den: 3, EntitlementSymbol: "00593S",
		}); err != nil {
			t.Fatal(err)
		}
		parentPos := led.Positions["005930"]
		childPos := led.Positions["00593S"]
		if parentPos == nil || childPos == nil {
			t.Fatalf("mode=%d expected parent and child positions", mode)
		}
		if childPos.Qty != q(3) || parentPos.Qty != q(7) {
			t.Fatalf("mode=%d unexpected spin-off qtys parent=%+v child=%+v", mode, parentPos.Qty, childPos.Qty)
		}
		if parentPos.CostBasisTicks+childPos.CostBasisTicks != origBasis {
			t.Fatalf("mode=%d spin-off basis drift: %d + %d != %d", mode, parentPos.CostBasisTicks, childPos.CostBasisTicks, origBasis)
		}
		marks := map[string]fixed.Price{"005930": p(40_000), "00593S": p(60_000)}
		if err := led.VerifyConservation(marks); err != nil {
			t.Fatalf("mode=%d conservation after spin-off failed: %v", mode, err)
		}

		if err := led.ApplyCorpAction(CorpAction{
			Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpTenderProRata, Num: 1, Den: 2, CashPerShare: p(60_000), TaxBps: fixed.NewBps(35),
		}); err != nil {
			t.Fatal(err)
		}
		if led.Positions["005930"].Qty != q(4) {
			t.Fatalf("mode=%d expected 4 remaining after floor(7*1/2)=3 accepted, got %+v", mode, led.Positions["005930"].Qty)
		}
		wantTax := int64(630 * fixed.Scale)
		if led.TaxesPaid.Ticks() != wantTax {
			t.Fatalf("mode=%d expected OTC tax %d, got %d", mode, wantTax, led.TaxesPaid.Ticks())
		}
		if err := led.VerifyConservation(marks); err != nil {
			t.Fatalf("mode=%d conservation after tender pro-rata failed: %v", mode, err)
		}

		if err := led.ApplyCorpAction(CorpAction{
			Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpAppraisalLock, Num: 1, Den: 2,
		}); err != nil {
			t.Fatal(err)
		}
		if led.Positions["005930"].LockedQty != q(2) || led.UnlockedQty("005930") != q(2) {
			t.Fatalf("mode=%d expected locked=2 unlocked=2, got %+v", mode, led.Positions["005930"])
		}
		if err := led.ApplyFill(FillEvent{Date: d3, SettleDate: d3, Symbol: "005930", Side: SideSell, Qty: q(3), Price: p(55_000), AllowShort: true, LocateID: "NSDS-1", MaturityDays: 90}); !errors.Is(err, ErrSharesLocked) {
			t.Fatalf("mode=%d expected ErrSharesLocked when selling across locked qty, got %v", mode, err)
		}
		if err := led.ApplyCorpAction(CorpAction{Date: d3, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpSplit, Num: 2, Den: 1}); !errors.Is(err, ErrSharesLocked) {
			t.Fatalf("mode=%d expected ErrSharesLocked on split while locked, got %v", mode, err)
		}
		if err := led.ApplyCorpAction(CorpAction{Date: d3, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpTenderProRata, Num: 1, Den: 2, CashPerShare: p(55_000)}); !errors.Is(err, ErrSharesLocked) {
			t.Fatalf("mode=%d expected ErrSharesLocked on tender while locked, got %v", mode, err)
		}
		if err := led.ApplyCorpAction(CorpAction{Date: d3, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpSpinOff, Num: 1, Den: 2, EntitlementSymbol: "00593T"}); !errors.Is(err, ErrSharesLocked) {
			t.Fatalf("mode=%d expected ErrSharesLocked on spin-off while locked, got %v", mode, err)
		}
		if err := led.ApplyCorpAction(CorpAction{
			Date: d3, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpAppraisalSettle, CashPerShare: p(58_000), TaxBps: fixed.NewBps(35),
		}); err != nil {
			t.Fatal(err)
		}
		if led.Positions["005930"].Qty != q(2) || !led.Positions["005930"].LockedQty.IsZero() {
			t.Fatalf("mode=%d expected qty=2 locked=0 after appraisal settle, got %+v", mode, led.Positions["005930"])
		}
		if err := led.VerifyConservation(marks); err != nil {
			t.Fatalf("mode=%d conservation after appraisal settle failed: %v", mode, err)
		}
	}

	ledShort := New(initCash, AccountingFIFO)
	if err := ledShort.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "000660", Side: SideSell, Qty: q(5), Price: p(100_000),
		AllowShort: true, LocateID: "NSDS-1", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledShort.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "000660", Market: instrument.MarketKRXKOSPI, Kind: CorpAppraisalLock, Num: 1, Den: 1,
	}); !errors.Is(err, ErrShortCorpActionConflict) {
		t.Fatalf("expected ErrShortCorpActionConflict on short appraisal lock, got %v", err)
	}
	if err := ledShort.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "000660", Market: instrument.MarketKRXKOSPI, Kind: CorpTenderProRata, Num: 1, Den: 2, CashPerShare: p(100_000),
	}); !errors.Is(err, ErrShortCorpActionConflict) {
		t.Fatalf("expected ErrShortCorpActionConflict on short tender, got %v", err)
	}
	if err := ledShort.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "000660", Market: instrument.MarketKRXKOSPI, Kind: CorpSpinOff, Num: 1, Den: 2, EntitlementSymbol: "00066S",
	}); !errors.Is(err, ErrShortCorpActionConflict) {
		t.Fatalf("expected ErrShortCorpActionConflict on short spin-off, got %v", err)
	}
}
