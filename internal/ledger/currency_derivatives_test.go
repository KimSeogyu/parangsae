package ledger

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func mustCash(t *testing.T, whole int64) fixed.Cash {
	t.Helper()
	c, err := fixed.CashFromInt(whole)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mustPrice(t *testing.T, whole int64) fixed.Price {
	t.Helper()
	p, err := fixed.PriceFromInt(whole)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mustPriceDec(t *testing.T, s string) fixed.Price {
	t.Helper()
	ticks, err := fixed.ParseDecimal(s)
	if err != nil {
		t.Fatal(err)
	}
	p, err := fixed.NewPrice(ticks)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mustQtyDec(t *testing.T, s string) fixed.Qty {
	t.Helper()
	ticks, err := fixed.ParseDecimal(s)
	if err != nil {
		t.Fatal(err)
	}
	q, err := fixed.NewQty(ticks)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func mustNotionalDec(t *testing.T, s string) fixed.Notional {
	t.Helper()
	ticks, err := fixed.ParseDecimal(s)
	if err != nil {
		t.Fatal(err)
	}
	n, err := fixed.NewNotional(ticks)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func mustRatioDec(t *testing.T, s string) fixed.Ratio {
	t.Helper()
	ticks, err := fixed.ParseDecimal(s)
	if err != nil {
		t.Fatal(err)
	}
	return fixed.NewRatio(ticks)
}

func TestSingleCurrencyZeroOverheadCompatibility(t *testing.T) {
	l := New(mustCash(t, 1_000_000), AccountingFIFO)
	if l.ForeignCash != nil || l.PendingByCurrency != nil || l.Contracts != nil || l.DerivPositions != nil {
		t.Fatal("expected multi-currency and derivative maps to stay nil on single-currency ledger")
	}
	if l.InitialByCurrency != nil || l.FXFlowByCurrency != nil || l.FundingByCurrency != nil {
		t.Fatal("expected attribution maps to stay nil on single-currency ledger")
	}
	if l.effectiveBaseCurrency() != CurrencyKRW {
		t.Fatalf("expected default base KRW, got %s", l.effectiveBaseCurrency())
	}
	d := timeline.MakeDate(2025, time.January, 15)
	if err := l.ApplyFill(FillEvent{
		Date: d, SettleDate: d, Symbol: "005930", Side: SideBuy,
		Qty: mustQtyDec(t, "10"), Price: mustPrice(t, 70_000), Fee: mustNotionalDec(t, "100"),
	}); err != nil {
		t.Fatal(err)
	}
	marks := map[string]fixed.Price{"005930": mustPrice(t, 72_000)}
	if err := l.VerifyConservation(marks); err != nil {
		t.Fatal(err)
	}
	if err := l.VerifyMultiConservation(marks, nil); err != nil {
		t.Fatal(err)
	}
}

func TestMultiCurrencyDepositFXAndPending(t *testing.T) {
	l, err := NewWithCurrency(mustCash(t, 1_350_000), CurrencyKRW, AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewWithCurrency(mustCash(t, 100), Currency("EUR"), AccountingFIFO); !errors.Is(err, ErrInvalidCurrency) {
		t.Fatalf("expected ErrInvalidCurrency, got %v", err)
	}
	if err := l.DepositCurrency(CurrencyKRW, mustCash(t, 1_350_000)); err != nil {
		t.Fatal(err)
	}
	if err := l.DepositCurrency(CurrencyUSD, mustCash(t, 500)); err != nil {
		t.Fatal(err)
	}
	if err := l.DepositCurrency(CurrencyUSD, fixed.NewCash(-1)); !errors.Is(err, fixed.ErrNegative) {
		t.Fatalf("expected ErrNegative, got %v", err)
	}
	if err := l.DepositCurrency(CurrencyUSD, fixed.NewCash(0)); !errors.Is(err, ErrZeroNotional) {
		t.Fatalf("expected ErrZeroNotional, got %v", err)
	}

	snap := l.Clone()
	if err := l.ConvertFX(FXConversion{
		From: CurrencyUSD, To: CurrencyUSDT, Amount: mustCash(t, 600),
		FXRate: mustPrice(t, 1), Fee: mustCash(t, 1),
	}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash, got %v", err)
	}
	if !reflect.DeepEqual(l, snap) {
		t.Fatal("failed ConvertFX did not roll back atomically")
	}

	if err := l.ConvertFX(FXConversion{
		From: CurrencyKRW, To: CurrencyUSD, Amount: mustCash(t, 1_350_000),
		FXRate: mustPriceDec(t, "0.00074074"), Fee: mustCash(t, 1_000),
	}); err != nil {
		t.Fatal(err)
	}
	if l.FXFlowByCurrency[CurrencyKRW].Ticks() != -mustCash(t, 1_351_000).Ticks() {
		t.Fatalf("unexpected KRW FXFlow: %d", l.FXFlowByCurrency[CurrencyKRW].Ticks())
	}
	if l.FXFlowByCurrency[CurrencyUSD].Ticks() <= 0 {
		t.Fatalf("expected positive USD FXFlow, got %d", l.FXFlowByCurrency[CurrencyUSD].Ticks())
	}

	if err := l.ConvertFX(FXConversion{
		From: CurrencyUSD, To: CurrencyUSDT, Amount: mustCash(t, 200),
		FXRate: mustPriceDec(t, "1.001"), Fee: mustCash(t, 2),
	}); err != nil {
		t.Fatal(err)
	}

	d1 := timeline.MakeDate(2025, time.February, 1)
	d2 := timeline.MakeDate(2025, time.February, 3)
	l.PendingByCurrency = map[Currency][]PendingSettlement{
		CurrencyUSD: {
			{SettleDate: d1, Amount: mustCash(t, 10), Tag: "fx_rebate"},
			{SettleDate: d2, Amount: mustCash(t, 20), Tag: "fx_rebate_later"},
		},
	}
	if err := addCurrencyMap(&l.RealizedByCurrency, CurrencyUSD, mustCash(t, 30).Ticks()); err != nil {
		t.Fatal(err)
	}
	pendingUSD, err := l.PendingCashOf(CurrencyUSD)
	if err != nil || pendingUSD.Ticks() != mustCash(t, 30).Ticks() {
		t.Fatalf("unexpected pending USD: %v %v", pendingUSD, err)
	}
	if err := l.SettlePendingCurrency(CurrencyUSD, d1); err != nil {
		t.Fatal(err)
	}
	pendingUSD, err = l.PendingCashOf(CurrencyUSD)
	if err != nil || pendingUSD.Ticks() != mustCash(t, 20).Ticks() {
		t.Fatalf("unexpected remaining pending USD: %v %v", pendingUSD, err)
	}

	for _, usdKRW := range []string{"1300", "1350", "1475.5"} {
		fx := map[Currency]fixed.Price{
			CurrencyUSD:  mustPriceDec(t, usdKRW),
			CurrencyUSDT: mustPriceDec(t, usdKRW),
		}
		if err := l.VerifyMultiConservation(nil, fx); err != nil {
			t.Fatalf("conservation failed at FX=%s: %v", usdKRW, err)
		}
	}
}

func TestPerpLifecycleFillsFlipFundingAndConservation(t *testing.T) {
	l, err := NewWithCurrency(mustCash(t, 1_000_000), CurrencyKRW, AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.DepositCurrency(CurrencyUSDT, mustCash(t, 10_000)); err != nil {
		t.Fatal(err)
	}
	spec := ContractSpec{
		Symbol:               "BTCUSDT-PERP",
		QuoteCurrency:        CurrencyUSDT,
		Multiplier:           mustRatioDec(t, "1"),
		InitialMarginBps:     fixed.NewBps(5000),
		MaintenanceMarginBps: fixed.NewBps(2500),
		IsPerpetual:          true,
	}
	if err := l.RegisterContract(spec); err != nil {
		t.Fatal(err)
	}
	if err := l.RegisterContract(spec); !errors.Is(err, ErrDuplicateContract) {
		t.Fatalf("expected ErrDuplicateContract, got %v", err)
	}
	badSpec := spec
	badSpec.Symbol = "BAD"
	badSpec.InitialMarginBps = fixed.NewBps(1000)
	if err := l.RegisterContract(badSpec); !errors.Is(err, ErrInvalidContract) {
		t.Fatalf("expected ErrInvalidContract, got %v", err)
	}

	d := timeline.MakeDate(2025, time.March, 1)
	if err := l.ApplyDerivFill(DerivFillEvent{
		Date: d, Symbol: "BTCUSDT-PERP", Side: SideBuy,
		Qty: mustQtyDec(t, "0.1"), Price: mustPrice(t, 50_000), Fee: mustNotionalDec(t, "5"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.ApplyDerivFill(DerivFillEvent{
		Date: d, Symbol: "BTCUSDT-PERP", Side: SideBuy,
		Qty: mustQtyDec(t, "0.1"), Price: mustPrice(t, 60_000), Fee: mustNotionalDec(t, "6"),
	}); err != nil {
		t.Fatal(err)
	}
	pos := l.DerivPositions["BTCUSDT-PERP"]
	if pos == nil || pos.SignedQty.Ticks() != mustQtyDec(t, "0.2").Ticks() {
		t.Fatalf("unexpected position after increase: %+v", pos)
	}
	if pos.EntryPrice.Ticks() != mustPrice(t, 55_000).Ticks() {
		t.Fatalf("expected weighted avg entry 55000, got %d", pos.EntryPrice.Ticks())
	}

	fundingRate := int64(100_000)
	if err := l.ApplyFunding("BTCUSDT-PERP", mustPrice(t, 60_000), fundingRate, d); err != nil {
		t.Fatal(err)
	}
	if pos.CumFunding.Ticks() != -mustCash(t, 12).Ticks() {
		t.Fatalf("expected -12 USDT funding on long, got %d", pos.CumFunding.Ticks())
	}

	fx := map[Currency]fixed.Price{CurrencyUSDT: mustPrice(t, 1350)}
	marks := map[string]fixed.Price{"BTCUSDT-PERP": mustPrice(t, 60_000)}
	if err := l.VerifyMultiConservation(marks, fx); err != nil {
		t.Fatal(err)
	}

	if err := l.ApplyDerivFill(DerivFillEvent{
		Date: d, Symbol: "BTCUSDT-PERP", Side: SideSell,
		Qty: mustQtyDec(t, "0.3"), Price: mustPrice(t, 65_000), Fee: mustNotionalDec(t, "15"),
	}); err != nil {
		t.Fatal(err)
	}
	pos = l.DerivPositions["BTCUSDT-PERP"]
	if pos == nil || pos.SignedQty.Ticks() != -mustQtyDec(t, "0.1").Ticks() {
		t.Fatalf("expected flipped short -0.1, got %+v", pos)
	}
	if l.RealizedByCurrency[CurrencyUSDT].Ticks() != mustCash(t, 2_000).Ticks() {
		t.Fatalf("expected realized PnL 2000 USDT on flip close, got %d", l.RealizedByCurrency[CurrencyUSDT].Ticks())
	}
	marks["BTCUSDT-PERP"] = mustPrice(t, 62_000)
	if err := l.VerifyMultiConservation(marks, fx); err != nil {
		t.Fatal(err)
	}

	if err := l.ApplyFunding("BTCUSDT-PERP", mustPrice(t, 62_000), fundingRate, d); err != nil {
		t.Fatal(err)
	}
	if err := l.ApplyDerivFill(DerivFillEvent{
		Date: d, Symbol: "BTCUSDT-PERP", Side: SideBuy,
		Qty: mustQtyDec(t, "0.1"), Price: mustPrice(t, 62_000), Fee: mustNotionalDec(t, "5"),
	}); err != nil {
		t.Fatal(err)
	}
	if len(l.DerivPositions) != 0 {
		t.Fatalf("expected flat DerivPositions after close, got %+v", l.DerivPositions)
	}
	if err := l.VerifyMultiConservation(nil, fx); err != nil {
		t.Fatal(err)
	}
}

func TestMarginStatusLiquidationAndBankruptcyConservation(t *testing.T) {
	l, err := NewWithCurrency(mustCash(t, 0), CurrencyUSDT, AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.DepositCurrency(CurrencyUSDT, mustCash(t, 1_000)); err != nil {
		t.Fatal(err)
	}
	spec := ContractSpec{
		Symbol:               "ETHUSDT-PERP",
		QuoteCurrency:        CurrencyUSDT,
		Multiplier:           mustRatioDec(t, "1"),
		InitialMarginBps:     fixed.NewBps(5000),
		MaintenanceMarginBps: fixed.NewBps(2500),
		IsPerpetual:          true,
	}
	if err := l.RegisterContract(spec); err != nil {
		t.Fatal(err)
	}
	d := timeline.MakeDate(2025, time.April, 1)
	if err := l.ApplyDerivFill(DerivFillEvent{
		Date: d, Symbol: "ETHUSDT-PERP", Side: SideBuy,
		Qty: mustQtyDec(t, "1"), Price: mustPrice(t, 2_000), Fee: mustNotionalDec(t, "0"),
	}); err != nil {
		t.Fatal(err)
	}

	fx := map[Currency]fixed.Price{}
	healthyMarks := map[string]fixed.Price{"ETHUSDT-PERP": mustPrice(t, 1_900)}
	snap, err := l.MarginStatus(healthyMarks, fx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.BelowMaintenance {
		t.Fatalf("expected healthy margin at 1900, got %+v", snap)
	}

	breachMarks := map[string]fixed.Price{"ETHUSDT-PERP": mustPrice(t, 1_200)}
	snap, err = l.MarginStatus(breachMarks, fx)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.BelowMaintenance {
		t.Fatalf("expected BelowMaintenance at 1200, got %+v", snap)
	}
	if err := l.Liquidate("ETHUSDT-PERP", mustPrice(t, 1_200), fixed.NewBps(50)); err != nil {
		t.Fatal(err)
	}
	if len(l.DerivPositions) != 0 {
		t.Fatal("expected position closed on liquidation")
	}
	if err := l.VerifyMultiConservation(nil, fx); err != nil {
		t.Fatal(err)
	}

	lGap, err := NewWithCurrency(mustCash(t, 1_000), CurrencyUSDT, AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	if err := lGap.RegisterContract(spec); err != nil {
		t.Fatal(err)
	}
	if err := lGap.ApplyDerivFill(DerivFillEvent{
		Date: d, Symbol: "ETHUSDT-PERP", Side: SideBuy,
		Qty: mustQtyDec(t, "1"), Price: mustPrice(t, 2_000), Fee: mustNotionalDec(t, "0"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := lGap.Liquidate("ETHUSDT-PERP", mustPrice(t, 500), fixed.NewBps(50)); err != nil {
		t.Fatal(err)
	}
	if lGap.Cash.Ticks() >= 0 {
		t.Fatalf("expected negative deficit cash after gap liquidation, got %d", lGap.Cash.Ticks())
	}
	if err := lGap.VerifyMultiConservation(nil, fx); err != nil {
		t.Fatalf("expected 0-tick conservation after gap liquidation, got %v", err)
	}
}

func TestFuturesExpiryAndFundingZeroCashDrawsMargin(t *testing.T) {
	exp := timeline.MakeDate(2025, time.June, 27)
	l, err := NewWithCurrency(mustCash(t, 500), CurrencyUSD, AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.RegisterContract(ContractSpec{
		Symbol:               "ES-202506",
		QuoteCurrency:        CurrencyUSD,
		Multiplier:           mustRatioDec(t, "1"),
		InitialMarginBps:     fixed.NewBps(5000),
		MaintenanceMarginBps: fixed.NewBps(2500),
		IsPerpetual:          false,
		Expiry:               exp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.ApplyDerivFill(DerivFillEvent{
		Date: exp, Symbol: "ES-202506", Side: SideBuy,
		Qty: mustQtyDec(t, "1"), Price: mustPrice(t, 1_000), Fee: mustNotionalDec(t, "0"),
	}); err != nil {
		t.Fatal(err)
	}
	if l.Cash.Ticks() != 0 {
		t.Fatalf("expected all 500 USD locked in SettledMargin, got cash=%d", l.Cash.Ticks())
	}
	if err := l.ApplyFunding("ES-202506", mustPrice(t, 1_000), 100_000, exp); err != nil {
		t.Fatal(err)
	}
	if l.DerivPositions["ES-202506"].SettledMargin.Ticks() != mustCash(t, 499).Ticks() {
		t.Fatalf("expected funding drawn from SettledMargin to 499, got %d", l.DerivPositions["ES-202506"].SettledMargin.Ticks())
	}
	if err := l.VerifyMultiConservation(map[string]fixed.Price{"ES-202506": mustPrice(t, 1_000)}, nil); err != nil {
		t.Fatal(err)
	}
	afterExp := exp.AddDays(1)
	if err := l.ApplyDerivFill(DerivFillEvent{
		Date: afterExp, Symbol: "ES-202506", Side: SideSell,
		Qty: mustQtyDec(t, "1"), Price: mustPrice(t, 1_000),
	}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("expected ErrInvalidAction after futures expiry, got %v", err)
	}
}

func TestVerifyMultiConservationDetectsAdversarialDrift(t *testing.T) {
	l, err := NewWithCurrency(mustCash(t, 1_000_000), CurrencyKRW, AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.DepositCurrency(CurrencyUSD, mustCash(t, 100)); err != nil {
		t.Fatal(err)
	}
	fx := map[Currency]fixed.Price{CurrencyUSD: mustPrice(t, 1350)}

	badCash := l.Clone()
	badCash.ForeignCash[CurrencyUSD] = fixed.NewCash(badCash.ForeignCash[CurrencyUSD].Ticks() + 1)
	if err := badCash.VerifyMultiConservation(nil, fx); !errors.Is(err, ErrConservationDrift) {
		t.Fatalf("expected ErrConservationDrift on 1-tick foreign cash drift, got %v", err)
	}

	if err := l.VerifyMultiConservation(nil, nil); !errors.Is(err, ErrConservationDrift) || !errors.Is(err, ErrMissingFXRate) {
		t.Fatalf("expected ErrConservationDrift+ErrMissingFXRate on missing USD rate, got %v", err)
	}

	badBaseRate := map[Currency]fixed.Price{CurrencyKRW: mustPrice(t, 2), CurrencyUSD: mustPrice(t, 1350)}
	if err := l.VerifyMultiConservation(nil, badBaseRate); !errors.Is(err, ErrConservationDrift) || !errors.Is(err, ErrMissingFXRate) {
		t.Fatalf("expected ErrConservationDrift+ErrMissingFXRate on invalid base rate, got %v", err)
	}
}
