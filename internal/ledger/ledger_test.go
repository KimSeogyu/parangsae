package ledger

import (
	"encoding/json"
	"errors"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestLedgerConservationReverseSplitCashInLieuAndRollback(t *testing.T) {
	initCash, _ := fixed.CashFromInt(10_000_000)
	l := New(initCash, AccountingFIFO)
	d1 := timeline.MakeDate(2024, time.March, 4)
	d3 := timeline.MakeDate(2024, time.March, 6)
	pBuy, _ := fixed.PriceFromInt(10_000)
	qBuy, _ := fixed.QtyFromInt(103)
	feeBuy, _ := fixed.NotionalFromInt(206)
	zeroN, _ := fixed.NewNotional(0)

	if err := l.ApplyFill(FillEvent{
		Date: d1, SettleDate: d3, Symbol: "005930", Side: SideBuy,
		Qty: qBuy, Price: pBuy, Fee: feeBuy, Tax: zeroN,
	}); err != nil {
		t.Fatalf("buy fill: %v", err)
	}
	marks := map[string]fixed.Price{"005930": pBuy}
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after buy: %v", err)
	}

	cilPrice, _ := fixed.PriceFromInt(50_000)
	if err := l.ApplyCorpAction(CorpAction{
		Date: d3, Symbol: "005930", Kind: CorpSplit, Num: 1, Den: 5, CashPerShare: cilPrice,
	}); err != nil {
		t.Fatalf("reverse split: %v", err)
	}
	if l.Positions["005930"].Qty.WholeInt() != 20 {
		t.Fatalf("expected 20 whole shares after 1:5 reverse split of 103, got %d", l.Positions["005930"].Qty.WholeInt())
	}
	marks["005930"] = cilPrice
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after reverse split cash-in-lieu: %v", err)
	}

	if err := l.AccrueIdleCashInterest(fixed.NewBps(-1), 30); !errors.Is(err, fixed.ErrNegative) {
		t.Fatalf("expected fixed.ErrNegative on negative rate, got %v", err)
	}
	if err := l.AccrueIdleCashInterest(fixed.NewBps(350), -1); !errors.Is(err, fixed.ErrNegative) {
		t.Fatalf("expected fixed.ErrNegative on negative days, got %v", err)
	}
	zeroLed := New(fixed.NewCash(0), AccountingFIFO)
	if err := zeroLed.AccrueIdleCashInterest(fixed.NewBps(-10), 1); !errors.Is(err, fixed.ErrNegative) {
		t.Fatalf("expected fixed.ErrNegative even when cash is zero, got %v", err)
	}
	if err := l.AccrueIdleCashInterest(fixed.NewBps(0), 30); err != nil {
		t.Fatalf("zero rate interest should no-op: %v", err)
	}
	if err := l.AccrueIdleCashInterest(fixed.NewBps(350), 0); err != nil {
		t.Fatalf("zero days interest should no-op: %v", err)
	}

	if err := l.AccrueIdleCashInterest(fixed.NewBps(350), 30); err != nil {
		t.Fatalf("idle interest: %v", err)
	}
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after idle interest: %v", err)
	}

	beforeCash := l.Cash
	hugeQty, _ := fixed.QtyFromInt(1_000_000)
	err := l.ApplyFill(FillEvent{
		Date: d3, SettleDate: d3, Symbol: "005930", Side: SideBuy,
		Qty: hugeQty, Price: cilPrice, Fee: zeroN, Tax: zeroN,
	})
	if !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash, got %v", err)
	}
	if l.Cash != beforeCash {
		t.Fatalf("failed fill must rollback cash atomically")
	}
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatalf("conservation after rollback: %v", err)
	}
}

func TestCorpActionMarketFieldJSONRoundTripAndOmitEmpty(t *testing.T) {
	d := timeline.MakeDate(2026, time.May, 4)
	defaultCA := CorpAction{Date: d, Symbol: "005930", Kind: CorpCashDividend}
	rawDefault, err := json.Marshal(defaultCA)
	if err != nil {
		t.Fatalf("marshal default CorpAction: %v", err)
	}
	if strings.Contains(string(rawDefault), `"market"`) {
		t.Fatalf("zero Market must omit market JSON field, got %s", rawDefault)
	}
	usCA := CorpAction{Date: d, Symbol: "AAPL", Market: instrument.MarketUS, Kind: CorpCashDividend}
	rawUS, err := json.Marshal(usCA)
	if err != nil {
		t.Fatalf("marshal US CorpAction: %v", err)
	}
	var decoded CorpAction
	if err := json.Unmarshal(rawUS, &decoded); err != nil {
		t.Fatalf("unmarshal US CorpAction: %v", err)
	}
	if decoded.Market != instrument.MarketUS {
		t.Fatalf("decoded.Market = %d, want MarketUS (%d)", decoded.Market, instrument.MarketUS)
	}
}

func TestCorpSplitPreservesFIFOLotsAndExactRationalCashInLieu(t *testing.T) {
	initCash, _ := fixed.CashFromInt(50_000_000)
	l := New(initCash, AccountingFIFO)
	d1 := timeline.MakeDate(2024, time.January, 2)
	d2 := timeline.MakeDate(2024, time.June, 3)
	d3 := timeline.MakeDate(2024, time.July, 1)
	d4 := timeline.MakeDate(2024, time.July, 15)
	zeroN, _ := fixed.NewNotional(0)

	q100, _ := fixed.QtyFromInt(100)
	p10k, _ := fixed.PriceFromInt(10_000)
	p20k, _ := fixed.PriceFromInt(20_000)
	if err := l.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q100, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	if err := l.ApplyFill(FillEvent{Date: d2, SettleDate: d2, Symbol: "005930", Side: SideBuy, Qty: q100, Price: p20k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}

	if err := l.ApplyCorpAction(CorpAction{Date: d3, Symbol: "005930", Kind: CorpSplit, Num: 2, Den: 1}); err != nil {
		t.Fatalf("2:1 forward split failed: %v", err)
	}
	pos := l.Positions["005930"]
	if len(pos.Lots) != 2 {
		t.Fatalf("expected 2 FIFO lots preserved after 2:1 split, got %d", len(pos.Lots))
	}
	if pos.Lots[0].Qty.WholeInt() != 200 || pos.Lots[0].AcquiredDate != d1 || pos.Lots[0].CostPrice.Ticks() != 5_000*fixed.Scale || pos.Lots[0].CostBasisTicks != 1_000_000*fixed.Scale {
		t.Fatalf("unexpected lot[0] after split: %+v", pos.Lots[0])
	}
	if pos.Lots[1].Qty.WholeInt() != 200 || pos.Lots[1].AcquiredDate != d2 || pos.Lots[1].CostPrice.Ticks() != 10_000*fixed.Scale || pos.Lots[1].CostBasisTicks != 2_000_000*fixed.Scale {
		t.Fatalf("unexpected lot[1] after split: %+v", pos.Lots[1])
	}
	marks := map[string]fixed.Price{"005930": p10k}
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatal(err)
	}

	q200, _ := fixed.QtyFromInt(200)
	if err := l.ApplyFill(FillEvent{Date: d4, SettleDate: d4, Symbol: "005930", Side: SideSell, Qty: q200, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	if l.RealizedPnL.Ticks() != 1_000_000*fixed.Scale {
		t.Fatalf("expected +1,000,000 KRW FIFO realized PnL, got %d ticks", l.RealizedPnL.Ticks())
	}
	if len(l.Positions["005930"].Lots) != 1 || l.Positions["005930"].Lots[0].AcquiredDate != d2 {
		t.Fatalf("expected surviving lot dated d2, got %+v", l.Positions["005930"].Lots)
	}
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatal(err)
	}

	l2 := New(initCash, AccountingFIFO)
	q10, _ := fixed.QtyFromInt(10)
	p30k, _ := fixed.PriceFromInt(30_000)
	if err := l2.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "000660", Side: SideBuy, Qty: q10, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	if err := l2.ApplyCorpAction(CorpAction{Date: d2, Symbol: "000660", Kind: CorpSplit, Num: 1, Den: 3}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("expected ErrInvalidAction when R > 0 and CashPerShare == 0, got %v", err)
	}
	cashBefore := l2.Cash.Ticks()
	if err := l2.ApplyCorpAction(CorpAction{Date: d2, Symbol: "000660", Kind: CorpSplit, Num: 1, Den: 3, CashPerShare: p30k}); err != nil {
		t.Fatalf("1:3 reverse split failed: %v", err)
	}
	if l2.Cash.Ticks()-cashBefore != 10_000*fixed.Scale {
		t.Fatalf("expected exact 10,000 KRW cash-in-lieu without intermediate tick truncation, got %d", l2.Cash.Ticks()-cashBefore)
	}
	if err := l2.VerifyConservation(map[string]fixed.Price{"000660": p30k}); err != nil {
		t.Fatal(err)
	}

	l3 := New(initCash, AccountingFIFO)
	microQty, _ := fixed.NewQty(1)
	if err := l3.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "035420", Side: SideBuy, Qty: microQty, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	if err := l3.ApplyCorpAction(CorpAction{Date: d2, Symbol: "035420", Kind: CorpSplit, Num: 1, Den: 5, CashPerShare: p30k}); err != nil {
		t.Fatalf("W==0 sub-share reverse split failed: %v", err)
	}
	if _, exists := l3.Positions["035420"]; exists {
		t.Fatalf("expected position deleted when W == 0")
	}
	if err := l3.VerifyConservation(nil); err != nil {
		t.Fatalf("W==0 reverse split broke conservation: %v", err)
	}

	hugeCash, _ := fixed.CashFromInt(30_000_000_000)
	l4 := New(hugeCash, AccountingFIFO)
	q1, _ := fixed.QtyFromInt(1)
	qBig, _ := fixed.QtyFromInt(999_999_999)
	p10, _ := fixed.PriceFromInt(10)
	p20, _ := fixed.PriceFromInt(20)
	if err := l4.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005380", Side: SideBuy, Qty: q1, Price: p10, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	if err := l4.ApplyFill(FillEvent{Date: d2, SettleDate: d2, Symbol: "005380", Side: SideBuy, Qty: qBig, Price: p20, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	pPost, _ := fixed.PriceFromInt(20_000_000_000)
	if err := l4.ApplyCorpAction(CorpAction{Date: d3, Symbol: "005380", Kind: CorpSplit, Num: 1, Den: 1_000_000_000, CashPerShare: pPost}); err != nil {
		t.Fatalf("carryBasis extreme reverse split failed: %v", err)
	}
	if len(l4.Positions["005380"].Lots) != 1 || l4.Positions["005380"].Qty.WholeInt() != 1 {
		t.Fatalf("expected 1 consolidated whole-share lot after carryBasis fold, got %+v", l4.Positions["005380"])
	}
	if err := l4.VerifyConservation(map[string]fixed.Price{"005380": pPost}); err != nil {
		t.Fatalf("carryBasis fold broke conservation: %v", err)
	}
}

func TestRandomizedMultiLotSplitAndSellConservation1000Trials(t *testing.T) {
	rng := rand.New(rand.NewSource(20261221))
	zeroN, _ := fixed.NewNotional(0)
	baseDate := timeline.MakeDate(2024, time.January, 2)
	modes := []LotAccounting{AccountingFIFO, AccountingAvgCost}

	for trial := 0; trial < 1000; trial++ {
		for _, mode := range modes {
			initCash, err := fixed.CashFromInt(5_000_000_000)
			if err != nil {
				t.Fatal(err)
			}
			l := New(initCash, mode)
			curDate := baseDate
			numBuys := 2 + rng.Intn(5)
			var lastPrice fixed.Price
			for b := 0; b < numBuys; b++ {
				qtyInt := int64(1 + rng.Intn(400))
				pxInt := int64(500 + rng.Intn(95_000))
				feeInt := int64(rng.Intn(200))
				q, _ := fixed.QtyFromInt(qtyInt)
				p, _ := fixed.PriceFromInt(pxInt)
				fee, _ := fixed.NotionalFromInt(feeInt)
				lastPrice = p
				if err := l.ApplyFill(FillEvent{
					Date: curDate, SettleDate: curDate, Symbol: "005930", Side: SideBuy,
					Qty: q, Price: p, Fee: fee, Tax: zeroN,
				}); err != nil {
					t.Fatalf("trial %d mode %d buy %d: %v", trial, mode, b, err)
				}
				if mode == AccountingAvgCost && l.Positions["005930"].Lots != nil {
					t.Fatalf("trial %d: expected nil Lots in AccountingAvgCost", trial)
				}
				if err := l.VerifyConservation(map[string]fixed.Price{"005930": lastPrice}); err != nil {
					t.Fatalf("trial %d mode %d post-buy conservation: %v", trial, mode, err)
				}
				curDate = curDate.AddDays(1)
			}

			numSplits := 1 + rng.Intn(3)
			for s := 0; s < numSplits; s++ {
				if l.Positions["005930"] == nil {
					break
				}
				num := int64(1 + rng.Intn(13))
				den := int64(1 + rng.Intn(17))
				cilPxInt := int64(1_000 + rng.Intn(150_000))
				cilPx, _ := fixed.PriceFromInt(cilPxInt)
				lastPrice = cilPx
				if err := l.ApplyCorpAction(CorpAction{
					Date: curDate, Symbol: "005930", Kind: CorpSplit,
					Num: num, Den: den, CashPerShare: cilPx,
				}); err != nil {
					t.Fatalf("trial %d mode %d split %d (%d:%d): %v", trial, mode, s, num, den, err)
				}
				if err := l.VerifyConservation(map[string]fixed.Price{"005930": lastPrice}); err != nil {
					t.Fatalf("trial %d mode %d post-split (%d:%d) conservation: %v", trial, mode, num, den, err)
				}
				curDate = curDate.AddDays(1)
			}

			if pos := l.Positions["005930"]; pos != nil && pos.Qty.WholeInt() > 1 {
				partShares := int64(1 + rng.Intn(int(pos.Qty.WholeInt()-1)))
				partQty, _ := fixed.QtyFromInt(partShares)
				sellPx, _ := fixed.PriceFromInt(int64(1_000 + rng.Intn(120_000)))
				fee, _ := fixed.NotionalFromInt(int64(rng.Intn(100)))
				tax, _ := fixed.NotionalFromInt(int64(rng.Intn(150)))
				settleDate := curDate.AddDays(2)
				if err := l.ApplyFill(FillEvent{
					Date: curDate, SettleDate: settleDate, Symbol: "005930", Side: SideSell,
					Qty: partQty, Price: sellPx, Fee: fee, Tax: tax,
				}); err != nil {
					t.Fatalf("trial %d mode %d partial sell: %v", trial, mode, err)
				}
				lastPrice = sellPx
				if err := l.VerifyConservation(map[string]fixed.Price{"005930": lastPrice}); err != nil {
					t.Fatalf("trial %d mode %d post-partial-sell conservation: %v", trial, mode, err)
				}
				curDate = settleDate
				if err := l.SettlePending(curDate); err != nil {
					t.Fatalf("trial %d mode %d settle pending: %v", trial, mode, err)
				}
				if err := l.VerifyConservation(map[string]fixed.Price{"005930": lastPrice}); err != nil {
					t.Fatalf("trial %d mode %d post-settle conservation: %v", trial, mode, err)
				}
			}

			if pos := l.Positions["005930"]; pos != nil {
				remQty := pos.Qty
				sellPx, _ := fixed.PriceFromInt(int64(1_000 + rng.Intn(120_000)))
				settleDate := curDate.AddDays(2)
				if err := l.ApplyFill(FillEvent{
					Date: curDate, SettleDate: settleDate, Symbol: "005930", Side: SideSell,
					Qty: remQty, Price: sellPx, Fee: zeroN, Tax: zeroN,
				}); err != nil {
					t.Fatalf("trial %d mode %d final close: %v", trial, mode, err)
				}
				if err := l.SettlePending(settleDate); err != nil {
					t.Fatal(err)
				}
				if len(l.Positions) != 0 || len(l.Pending) != 0 {
					t.Fatalf("trial %d mode %d expected flat portfolio and zero pending", trial, mode)
				}
				if err := l.VerifyConservation(nil); err != nil {
					t.Fatalf("trial %d mode %d final flat conservation: %v", trial, mode, err)
				}
			}
		}
	}
}

func TestApplyFillValidationAvgCostLotMismatchAndDeficitSell(t *testing.T) {
	initCash, _ := fixed.CashFromInt(1_000_000)
	l := New(initCash, AccountingFIFO)
	d1 := timeline.MakeDate(2024, time.May, 2)
	d3 := timeline.MakeDate(2024, time.May, 6)
	p10k, _ := fixed.PriceFromInt(10_000)
	q10, _ := fixed.QtyFromInt(10)
	zeroP, _ := fixed.NewPrice(0)
	zeroQ, _ := fixed.NewQty(0)
	zeroN, _ := fixed.NewNotional(0)

	if err := l.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: 0, Qty: q10, Price: p10k}); !errors.Is(err, ErrInvalidSide) {
		t.Fatalf("expected ErrInvalidSide, got %v", err)
	}
	if err := l.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: 99, Qty: q10, Price: p10k}); !errors.Is(err, ErrInvalidSide) {
		t.Fatalf("expected ErrInvalidSide for side 99, got %v", err)
	}
	if err := l.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q10, Price: zeroP}); !errors.Is(err, ErrZeroPrice) {
		t.Fatalf("expected ErrZeroPrice, got %v", err)
	}
	if err := l.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: zeroQ, Price: p10k}); !errors.Is(err, ErrZeroQty) {
		t.Fatalf("expected ErrZeroQty, got %v", err)
	}
	if err := l.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "", Side: SideBuy, Qty: q10, Price: p10k}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("expected ErrInvalidAction for empty symbol, got %v", err)
	}

	if err := l.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q10, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	savedLots := l.Positions["005930"].Lots
	l.Positions["005930"].Lots = nil
	if err := l.VerifyConservation(map[string]fixed.Price{"005930": p10k}); !errors.Is(err, ErrConservationDrift) || !errors.Is(err, ErrLotMismatch) {
		t.Fatalf("expected ErrConservationDrift+ErrLotMismatch on nil FIFO lots, got %v", err)
	}
	if err := l.ApplyFill(FillEvent{Date: d3, SettleDate: d3, Symbol: "005930", Side: SideSell, Qty: q10, Price: p10k, Fee: zeroN, Tax: zeroN}); !errors.Is(err, ErrLotMismatch) {
		t.Fatalf("expected ErrLotMismatch without AvgCost fallback, got %v", err)
	}
	l.Positions["005930"].Lots = savedLots

	q5, _ := fixed.QtyFromInt(5)
	l.Positions["005930"].Lots = []TaxLot{{Qty: q5, CostPrice: p10k, CostBasisTicks: 50_000 * fixed.Scale, AcquiredDate: d1}}
	if err := l.ApplyFill(FillEvent{Date: d3, SettleDate: d3, Symbol: "005930", Side: SideSell, Qty: q10, Price: p10k, Fee: zeroN, Tax: zeroN}); !errors.Is(err, ErrLotMismatch) {
		t.Fatalf("expected ErrLotMismatch when FIFO lots have fewer shares than pos.Qty, got %v", err)
	}
	if err := l.ApplyFill(FillEvent{Date: d3, SettleDate: d3, Symbol: "005930", Side: SideSell, Qty: q5, Price: p10k, Fee: zeroN, Tax: zeroN}); !errors.Is(err, ErrLotMismatch) {
		t.Fatalf("expected ErrLotMismatch on partial sell leaving out-of-sync remaining position, got %v", err)
	}
	l.Positions["005930"].Lots = savedLots

	exactCash, _ := fixed.CashFromInt(100_000)
	deficitLed := New(exactCash, AccountingFIFO)
	if err := deficitLed.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q10, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	p1k, _ := fixed.PriceFromInt(1_000)
	hugeFee, _ := fixed.NotionalFromInt(15_000)
	if err := deficitLed.ApplyFill(FillEvent{
		Date: d1, SettleDate: d3, Symbol: "005930", Side: SideSell,
		Qty: q10, Price: p1k, Fee: hugeFee, Tax: zeroN,
	}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected deficit T+2 sell with 0 settled cash to fail with ErrInsufficientCash, got %v", err)
	}
	if deficitLed.Positions["005930"].Qty != q10 || len(deficitLed.Pending) != 0 {
		t.Fatalf("failed deficit sell must rollback atomically")
	}

	fundedCash, _ := fixed.CashFromInt(110_000)
	fundedLed := New(fundedCash, AccountingFIFO)
	if err := fundedLed.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q10, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	if err := fundedLed.ApplyFill(FillEvent{
		Date: d1, SettleDate: d3, Symbol: "005930", Side: SideSell,
		Qty: q10, Price: p1k, Fee: hugeFee, Tax: zeroN,
	}); err != nil {
		t.Fatalf("funded deficit sell should deduct deficit immediately from settled cash: %v", err)
	}
	if len(fundedLed.Pending) != 0 || fundedLed.Cash.Ticks() != 5_000*fixed.Scale {
		t.Fatalf("expected 0 pending and 5,000 KRW remaining cash, got pending=%d cash=%d", len(fundedLed.Pending), fundedLed.Cash.Ticks())
	}
	if err := fundedLed.VerifyConservation(nil); err != nil {
		t.Fatalf("conservation failed after funded deficit sell: %v", err)
	}

	zeroNetLed := New(exactCash, AccountingFIFO)
	if err := zeroNetLed.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q10, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	fee10k, _ := fixed.NotionalFromInt(10_000)
	if err := zeroNetLed.ApplyFill(FillEvent{
		Date: d1, SettleDate: d3, Symbol: "005930", Side: SideSell,
		Qty: q10, Price: p1k, Fee: fee10k, Tax: zeroN,
	}); err != nil {
		t.Fatalf("zero-net-proceeds T+2 sell failed: %v", err)
	}
	if len(zeroNetLed.Pending) != 0 {
		t.Fatalf("zero-net-proceeds sell must not enqueue 0-tick PendingSettlement")
	}
	if err := zeroNetLed.VerifyConservation(nil); err != nil {
		t.Fatal(err)
	}
}

func TestSettlePendingFastPathNoCloneWhenNothingDue(t *testing.T) {
	initCash, _ := fixed.CashFromInt(1_000_000)
	l := New(initCash, AccountingFIFO)
	d1 := timeline.MakeDate(2024, time.March, 4)
	d2 := timeline.MakeDate(2024, time.March, 5)
	d3 := timeline.MakeDate(2024, time.March, 6)
	p10k, _ := fixed.PriceFromInt(10_000)
	q10, _ := fixed.QtyFromInt(10)
	zeroN, _ := fixed.NewNotional(0)

	if err := l.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q10, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	allocsEmpty := testing.AllocsPerRun(50, func() {
		if err := l.SettlePending(d1); err != nil {
			t.Fatal(err)
		}
	})
	if allocsEmpty != 0 {
		t.Fatalf("expected 0 allocations when Pending is empty, got %v", allocsEmpty)
	}

	q5, _ := fixed.QtyFromInt(5)
	if err := l.ApplyFill(FillEvent{Date: d1, SettleDate: d3, Symbol: "005930", Side: SideSell, Qty: q5, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	allocsNotDue := testing.AllocsPerRun(50, func() {
		if err := l.SettlePending(d2); err != nil {
			t.Fatal(err)
		}
	})
	if allocsNotDue != 0 {
		t.Fatalf("expected 0 allocations when no Pending entries are due, got %v", allocsNotDue)
	}
	if err := l.SettlePending(d3); err != nil {
		t.Fatal(err)
	}
	if len(l.Pending) != 0 {
		t.Fatalf("expected Pending cleared on d3")
	}
	if err := l.VerifyConservation(map[string]fixed.Price{"005930": p10k}); err != nil {
		t.Fatal(err)
	}
}

func TestRightsEntitlementExerciseDividendAndDelist(t *testing.T) {
	initCash, _ := fixed.CashFromInt(10_000_000)
	l := New(initCash, AccountingFIFO)
	d1 := timeline.MakeDate(2024, time.March, 4)
	d2 := timeline.MakeDate(2024, time.March, 10)
	d3 := timeline.MakeDate(2024, time.March, 15)
	d4 := timeline.MakeDate(2024, time.April, 5)
	zeroN, _ := fixed.NewNotional(0)
	zeroP, _ := fixed.NewPrice(0)

	q100, _ := fixed.QtyFromInt(100)
	p60k, _ := fixed.PriceFromInt(60_000)
	p45k, _ := fixed.PriceFromInt(45_000)
	p12k, _ := fixed.PriceFromInt(12_000)

	if err := l.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q100, Price: p60k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}

	if err := l.ApplyCorpAction(CorpAction{Date: d2, Symbol: "005930", Kind: CorpRightsEntitlement, Num: 1, Den: 5, EntitlementSymbol: "005930"}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("expected ErrInvalidAction when EntitlementSymbol == Symbol, got %v", err)
	}
	if err := l.ApplyCorpAction(CorpAction{Date: d2, Symbol: "005930", Kind: CorpRightsEntitlement, Num: 1, Den: 5, EntitlementSymbol: "005930R", CashPerShare: p45k}); err != nil {
		t.Fatalf("rights entitlement failed: %v", err)
	}
	if l.Positions["005930R"] == nil || l.Positions["005930R"].Qty.WholeInt() != 20 || l.Positions["005930R"].CostBasisTicks != 0 {
		t.Fatalf("unexpected entitlement position: %+v", l.Positions["005930R"])
	}
	marks := map[string]fixed.Price{"005930": p60k, "005930R": p12k}
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatal(err)
	}

	if err := l.ApplyFill(FillEvent{Date: d3, SettleDate: d3, Symbol: "005930", Side: SideSell, Qty: q100, Price: p60k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	if l.Positions["005930"] != nil {
		t.Fatalf("expected underlying 005930 sold flat prior to exercise")
	}

	if err := l.ApplyCorpAction(CorpAction{Date: d4, Symbol: "005930", Kind: CorpRightsExercise, EntitlementSymbol: "005930R", Num: 1, Den: 1, CashPerShare: zeroP}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("expected ErrInvalidAction for zero exercise CashPerShare, got %v", err)
	}
	pHuge, _ := fixed.PriceFromInt(1_000_000)
	if err := l.ApplyCorpAction(CorpAction{Date: d4, Symbol: "005930", Kind: CorpRightsExercise, EntitlementSymbol: "005930R", Num: 1, Den: 1, CashPerShare: pHuge}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash on underfunded exercise, got %v", err)
	}
	if l.Positions["005930R"] == nil || l.Positions["005930"] != nil {
		t.Fatalf("failed exercise must rollback atomically")
	}

	if err := l.ApplyCorpAction(CorpAction{Date: d4, Symbol: "005930", Kind: CorpRightsExercise, EntitlementSymbol: "005930R", Num: 1, Den: 1, CashPerShare: p45k}); err != nil {
		t.Fatalf("rights exercise after selling underlying failed: %v", err)
	}
	if l.Positions["005930R"] != nil {
		t.Fatalf("expected 005930R deleted after exercise")
	}
	uPos := l.Positions["005930"]
	if uPos == nil || uPos.Qty.WholeInt() != 20 || uPos.CostBasisTicks != 900_000*fixed.Scale {
		t.Fatalf("unexpected exercised underlying position: %+v", uPos)
	}
	if len(uPos.Lots) != 1 || uPos.Lots[0].AcquiredDate != d4 || uPos.Lots[0].CostPrice != p45k || uPos.Lots[0].CostBasisTicks != 900_000*fixed.Scale {
		t.Fatalf("unexpected exercised FIFO lot: %+v", uPos.Lots)
	}
	if l.RealizedPnL.Ticks() != 0 {
		t.Fatalf("exercise must book 0 realized PnL, got %d", l.RealizedPnL.Ticks())
	}
	if err := l.VerifyConservation(map[string]fixed.Price{"005930": p60k}); err != nil {
		t.Fatal(err)
	}

	if err := l.ApplyCorpAction(CorpAction{Date: d4, Symbol: "000660", Kind: CorpRightsExercise, EntitlementSymbol: "000660R", Num: 1, Den: 1, CashPerShare: p45k}); err != nil {
		t.Fatalf("unheld rights exercise must no-op: %v", err)
	}

	q1, _ := fixed.QtyFromInt(1)
	p5k, _ := fixed.PriceFromInt(5_000)
	if err := l.ApplyFill(FillEvent{Date: d4, SettleDate: d4, Symbol: "035420R", Side: SideBuy, Qty: q1, Price: p5k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	if err := l.ApplyCorpAction(CorpAction{Date: d4, Symbol: "035420", Kind: CorpRightsExercise, EntitlementSymbol: "035420R", Num: 1, Den: 2, CashPerShare: p45k}); err != nil {
		t.Fatalf("odd-lot 0-share rights exercise failed: %v", err)
	}
	if l.Positions["035420R"] != nil || l.Positions["035420"] != nil || l.RealizedPnL.Ticks() != -5_000*fixed.Scale {
		t.Fatalf("expected odd-lot 0-share rights basis written off to RealizedPnL, got pnl=%d", l.RealizedPnL.Ticks())
	}
	if err := l.VerifyConservation(map[string]fixed.Price{"005930": p60k}); err != nil {
		t.Fatal(err)
	}

	divPx, _ := fixed.PriceFromInt(500)
	if err := l.ApplyCorpAction(CorpAction{Date: d4, Symbol: "005930", Kind: CorpCashDividend, CashPerShare: divPx}); err != nil {
		t.Fatal(err)
	}
	if l.DividendsEarned.Ticks() != 10_000*fixed.Scale {
		t.Fatalf("unexpected dividend ticks: %d", l.DividendsEarned.Ticks())
	}
	if err := l.ApplyCorpAction(CorpAction{Date: d4, Symbol: "005930", Kind: CorpDelist, CashPerShare: zeroP}); err != nil {
		t.Fatal(err)
	}
	if len(l.Positions) != 0 {
		t.Fatalf("expected delisted position removed")
	}
	if err := l.VerifyConservation(nil); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyConservationInvariantsAndDeterministicSymbolOrder(t *testing.T) {
	negLed := New(fixed.NewCash(-1), AccountingFIFO)
	if err := negLed.VerifyConservation(nil); !errors.Is(err, ErrConservationDrift) {
		t.Fatalf("expected ErrConservationDrift on negative settled cash, got %v", err)
	}

	initCash, _ := fixed.CashFromInt(1_000_000)
	badPend := New(initCash, AccountingFIFO)
	badPend.Pending = []PendingSettlement{{SettleDate: timeline.MakeDate(2024, time.March, 5), Amount: fixed.NewCash(0), Tag: "005930"}}
	if err := badPend.VerifyConservation(nil); !errors.Is(err, ErrConservationDrift) {
		t.Fatalf("expected ErrConservationDrift on 0-tick PendingSettlement, got %v", err)
	}

	avgLed := New(initCash, AccountingAvgCost)
	d1 := timeline.MakeDate(2024, time.March, 4)
	q10, _ := fixed.QtyFromInt(10)
	p10k, _ := fixed.PriceFromInt(10_000)
	zeroN, _ := fixed.NewNotional(0)
	if err := avgLed.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q10, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	if err := avgLed.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "000660", Side: SideBuy, Qty: q10, Price: p10k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		err := avgLed.VerifyConservation(map[string]fixed.Price{})
		if !errors.Is(err, ErrConservationDrift) || !strings.Contains(err.Error(), "missing mark for 000660") {
			t.Fatalf("iteration %d: expected deterministic sorted missing mark for 000660, got %v", i, err)
		}
	}
	avgLed.Positions["005930"].Lots = []TaxLot{{Qty: q10, CostPrice: p10k, CostBasisTicks: 100_000 * fixed.Scale, AcquiredDate: d1}}
	if err := avgLed.VerifyConservation(map[string]fixed.Price{"000660": p10k, "005930": p10k}); !errors.Is(err, ErrConservationDrift) || !errors.Is(err, ErrLotMismatch) {
		t.Fatalf("expected ErrConservationDrift on non-empty Lots in AccountingAvgCost, got %v", err)
	}
}

func TestCorpSplitSaturatesInformationalLotCostPriceAndRejectsInvalidAccounting(t *testing.T) {
	initCash, _ := fixed.CashFromInt(100_000_000)
	l := New(initCash, AccountingFIFO)
	avg := New(initCash, AccountingAvgCost)
	d1 := timeline.MakeDate(2024, time.January, 2)
	d2 := timeline.MakeDate(2024, time.February, 1)
	d3 := timeline.MakeDate(2024, time.March, 4)
	d4 := timeline.MakeDate(2024, time.March, 11)
	zeroN, _ := fixed.NewNotional(0)

	q1, _ := fixed.QtyFromInt(1)
	p100k, _ := fixed.PriceFromInt(100_000)
	q999k, _ := fixed.QtyFromInt(999_999)
	p10, _ := fixed.PriceFromInt(10)

	for _, led := range []*Ledger{l, avg} {
		if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q1, Price: p100k, Fee: zeroN, Tax: zeroN}); err != nil {
			t.Fatal(err)
		}
		if err := led.ApplyFill(FillEvent{Date: d2, SettleDate: d2, Symbol: "005930", Side: SideBuy, Qty: q999k, Price: p10, Fee: zeroN, Tax: zeroN}); err != nil {
			t.Fatal(err)
		}
	}

	pPost, _ := fixed.PriceFromInt(10_100_000)
	for _, led := range []*Ledger{l, avg} {
		if err := led.ApplyCorpAction(CorpAction{Date: d3, Symbol: "005930", Kind: CorpSplit, Num: 1, Den: 1_000_000, CashPerShare: pPost}); err != nil {
			t.Fatalf("expected 1:1,000,000 reverse split after DCA to succeed: %v", err)
		}
		if err := led.VerifyConservation(map[string]fixed.Price{"005930": pPost}); err != nil {
			t.Fatalf("conservation failed after reverse split: %v", err)
		}
	}
	wantLotPrice := int64(10_099_990) * fixed.Scale
	if len(l.Positions["005930"].Lots) != 1 || l.Positions["005930"].Lots[0].Qty != q1 || l.Positions["005930"].Lots[0].CostPrice.Ticks() != wantLotPrice {
		t.Fatalf("expected 1 consolidated whole-share lot with CostPrice %d, got %+v", wantLotPrice, l.Positions["005930"].Lots)
	}
	if _, err := splitLotCostPrice(math.MaxInt64, 1); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected fixed.ErrOverflow from overflowing splitLotCostPrice, got %v", err)
	}
	for _, led := range []*Ledger{l, avg} {
		if err := led.ApplyFill(FillEvent{Date: d4, SettleDate: d4, Symbol: "005930", Side: SideSell, Qty: q1, Price: pPost, Fee: zeroN, Tax: zeroN}); err != nil {
			t.Fatal(err)
		}
		if err := led.VerifyConservation(nil); err != nil {
			t.Fatal(err)
		}
	}
	if l.Cash != avg.Cash || l.RealizedPnL != avg.RealizedPnL {
		t.Fatalf("FIFO vs AvgCost terminal mismatch: cash %d vs %d, pnl %d vs %d", l.Cash.Ticks(), avg.Cash.Ticks(), l.RealizedPnL.Ticks(), avg.RealizedPnL.Ticks())
	}

	seqLed := New(initCash, AccountingFIFO)
	if err := seqLed.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "000660", Side: SideBuy, Qty: q1, Price: p100k, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	if err := seqLed.ApplyFill(FillEvent{Date: d2, SettleDate: d2, Symbol: "000660", Side: SideBuy, Qty: q999k, Price: p10, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := seqLed.ApplyCorpAction(CorpAction{Date: d3.AddDays(i), Symbol: "000660", Kind: CorpSplit, Num: 1, Den: 1_000, CashPerShare: pPost}); err != nil {
			t.Fatalf("sequential 1:1000 split %d failed: %v", i, err)
		}
	}
	if err := seqLed.VerifyConservation(map[string]fixed.Price{"000660": pPost}); err != nil {
		t.Fatal(err)
	}

	if defLed := New(initCash, 0); defLed.Accounting != AccountingFIFO {
		t.Fatalf("expected New(..., 0) to normalize to AccountingFIFO, got %d", defLed.Accounting)
	}

	badLed := New(initCash, LotAccounting(99))
	if err := badLed.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q1, Price: p10, Fee: zeroN, Tax: zeroN}); !errors.Is(err, ErrInvalidAccounting) {
		t.Fatalf("expected ErrInvalidAccounting on buy fill, got %v", err)
	}
	if badLed.Cash != initCash || len(badLed.Positions) != 0 {
		t.Fatalf("rejected invalid-accounting fill mutated ledger state")
	}
	if err := badLed.ApplyCorpAction(CorpAction{Date: d1, Symbol: "005930", Kind: CorpCashDividend, CashPerShare: p10}); !errors.Is(err, ErrInvalidAccounting) {
		t.Fatalf("expected ErrInvalidAccounting on corp action, got %v", err)
	}
	if err := badLed.VerifyConservation(nil); !errors.Is(err, ErrConservationDrift) || !errors.Is(err, ErrInvalidAccounting) {
		t.Fatalf("expected ErrConservationDrift+ErrInvalidAccounting on VerifyConservation, got %v", err)
	}

	mutLed := New(initCash, AccountingFIFO)
	if err := mutLed.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q1, Price: p10, Fee: zeroN, Tax: zeroN}); err != nil {
		t.Fatal(err)
	}
	mutLed.Accounting = LotAccounting(77)
	if err := mutLed.ApplyFill(FillEvent{Date: d2, SettleDate: d2, Symbol: "005930", Side: SideSell, Qty: q1, Price: p10, Fee: zeroN, Tax: zeroN}); !errors.Is(err, ErrInvalidAccounting) {
		t.Fatalf("expected ErrInvalidAccounting on sell fill after invalid mode mutation, got %v", err)
	}
	if err := mutLed.ApplyCorpAction(CorpAction{Date: d2, Symbol: "005930", Kind: CorpSplit, Num: 2, Den: 1}); !errors.Is(err, ErrInvalidAccounting) {
		t.Fatalf("expected ErrInvalidAccounting on split after invalid mode mutation, got %v", err)
	}
}

func TestVerifyConservationBootstrappedNegativeSettledCashCoveredByPositions(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.May, 6)
	dSettle := timeline.MakeDate(2026, time.May, 8)
	px50k, _ := fixed.PriceFromInt(50_000)
	qty200, _ := fixed.QtyFromInt(200)
	basisTicks := int64(10_000_000) * fixed.Scale
	negCash, _ := fixed.CashFromInt(-15_000)
	initCash := fixed.NewCash(negCash.Ticks() + basisTicks)

	led := &Ledger{
		InitialCash: initCash,
		Cash:        negCash,
		Positions: map[string]*Position{
			"005930": {
				Symbol: "005930",
				Qty:    qty200,
				Lots: []TaxLot{
					{
						Qty:            qty200,
						CostPrice:      px50k,
						CostBasisTicks: basisTicks,
						AcquiredDate:   d1,
					},
				},
				CostBasisTicks: basisTicks,
			},
		},
		Accounting: AccountingFIFO,
	}
	if err := led.VerifyConservation(map[string]fixed.Price{"005930": px50k}); err != nil {
		t.Fatalf("expected bootstrapped -15,000 KRW T+2 settled cash covered by 10,000,000 KRW shares to pass VerifyConservation, got %v", err)
	}
	fee, _ := fixed.NotionalFromInt(2_000)
	tax, _ := fixed.NotionalFromInt(20_000)
	if err := led.ApplyFill(FillEvent{
		Date:       d1,
		SettleDate: dSettle,
		Symbol:     "005930",
		Side:       SideSell,
		Qty:        qty200,
		Price:      px50k,
		Fee:        fee,
		Tax:        tax,
	}); err != nil {
		t.Fatalf("ApplyFill sell failed: %v", err)
	}
	if err := led.VerifyConservation(nil); err != nil {
		t.Fatalf("expected VerifyConservation to pass while T+2 sell receivable covers -15,000 KRW settled cash, got %v", err)
	}
	if err := led.SettlePending(dSettle); err != nil {
		t.Fatal(err)
	}
	if err := led.VerifyConservation(nil); err != nil {
		t.Fatalf("expected VerifyConservation to pass after T+2 settlement, got %v", err)
	}
}
