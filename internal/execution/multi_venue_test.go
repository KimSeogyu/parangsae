package execution

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type stubMultiVenuePort struct {
	mode    Mode
	account AccountState
	orders  []OrderRequest
}

func (p *stubMultiVenuePort) Mode() Mode { return p.mode }

func (p *stubMultiVenuePort) SubmitOrder(_ context.Context, req OrderRequest) (OrderReport, error) {
	p.orders = append(p.orders, req)
	return OrderReport{
		ClientOrderID: req.ClientOrderID,
		BrokerOrderID: "BRK-" + req.ClientOrderID,
		State:         StateAcked,
	}, nil
}

func (p *stubMultiVenuePort) CancelOrder(_ context.Context, req CancelRequest) (OrderReport, error) {
	return OrderReport{ClientOrderID: req.ClientOrderID, State: StateCanceled}, nil
}

func (p *stubMultiVenuePort) QueryOrder(_ context.Context, req QueryOrderRequest) (OrderReport, error) {
	return OrderReport{ClientOrderID: req.ClientOrderID, State: StateAcked}, nil
}

func (p *stubMultiVenuePort) FetchAccountState(_ context.Context) (AccountState, error) {
	return p.account, nil
}

func TestDispatchFractionalQuantitiesAndTIFIOCFOK(t *testing.T) {
	port := &stubMultiVenuePort{mode: ModePaper}
	g, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(100_000_000)
	local := ledger.New(initCash, ledger.AccountingFIFO)
	fracQty, _ := fixed.NewQty(fixed.Scale / 4)
	px100, _ := fixed.PriceFromInt(100)

	for _, tc := range []struct {
		id     string
		market instrument.Market
		tif    TimeInForce
	}{
		{"us-ioc", instrument.MarketUS, TIFIOC},
		{"crypto-spot-fok", instrument.MarketCryptoSpot, TIFFOK},
		{"crypto-perp-gtc", instrument.MarketCryptoPerp, TIFGTC},
	} {
		rep, dErr := g.Dispatch(context.Background(), local, OrderRequest{
			ClientOrderID: tc.id,
			Symbol:        "BTCUSDT",
			Market:        tc.market,
			Side:          ledger.SideBuy,
			Type:          OrderLimit,
			TIF:           tc.tif,
			Qty:           fracQty,
			LimitPrice:    px100,
			ApprovalEpoch: g.CurrentHaltEpoch(),
		})
		if dErr != nil || rep.State != StateAcked {
			t.Fatalf("%s fractional dispatch failed: rep=%+v err=%v", tc.id, rep, dErr)
		}
	}

	for _, mkt := range []instrument.Market{0, instrument.MarketKRXKOSPI, instrument.MarketKRXKOSDAQ, instrument.MarketKRXETF} {
		if _, dErr := g.Dispatch(context.Background(), local, OrderRequest{
			ClientOrderID: "krx-frac",
			Symbol:        "005930",
			Market:        mkt,
			Side:          ledger.SideBuy,
			Type:          OrderLimit,
			TIF:           TIFDay,
			Qty:           fracQty,
			LimitPrice:    px100,
			ApprovalEpoch: g.CurrentHaltEpoch(),
		}); !errors.Is(dErr, ErrInvalidOrder) {
			t.Fatalf("market %v fractional qty must fail ErrInvalidOrder, got %v", mkt, dErr)
		}
	}
}

func TestDispatchReduceOnlyBuyOnShortSpotAndDerivPerp(t *testing.T) {
	port := &stubMultiVenuePort{mode: ModePaper}
	g, err := NewGuardedExecutor(port, LiveSafetyFlags{Mode: ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(1_000_000)
	local, err := ledger.NewWithCurrency(initCash, ledger.CurrencyUSDT, ledger.AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.RegisterContract(ledger.ContractSpec{
		Symbol:               "ETHUSDT",
		QuoteCurrency:        ledger.CurrencyUSDT,
		Multiplier:           fixed.NewRatio(fixed.Scale),
		InitialMarginBps:     fixed.NewBps(1000),
		MaintenanceMarginBps: fixed.NewBps(500),
		IsPerpetual:          true,
	}); err != nil {
		t.Fatal(err)
	}
	qHalf, _ := fixed.NewQty(fixed.Scale / 2)
	qOne, _ := fixed.NewQty(fixed.Scale)
	qQuarter, _ := fixed.NewQty(fixed.Scale / 4)
	px2000, _ := fixed.PriceFromInt(2_000)
	if err := local.ApplyDerivFill(ledger.DerivFillEvent{
		Date:   timeline.MakeDate(2024, time.May, 2),
		Symbol: "ETHUSDT",
		Side:   ledger.SideSell,
		Qty:    qHalf,
		Price:  px2000,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := g.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "ro-buy-excess",
		Symbol:        "ETHUSDT",
		Market:        instrument.MarketCryptoPerp,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		TIF:           TIFIOC,
		Qty:           qOne,
		ExpectedPrice: px2000,
		ReduceOnly:    true,
		ApprovalEpoch: g.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrReduceOnlyViolation) {
		t.Fatalf("expected ErrReduceOnlyViolation for over-sized reduce-only buy, got %v", err)
	}

	rep, err := g.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "ro-buy-part1",
		Symbol:        "ETHUSDT",
		Market:        instrument.MarketCryptoPerp,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFGTC,
		Qty:           qQuarter,
		LimitPrice:    px2000,
		ReduceOnly:    true,
		ApprovalEpoch: g.CurrentHaltEpoch(),
	})
	if err != nil || rep.State != StateAcked {
		t.Fatalf("first partial reduce-only buy failed: rep=%+v err=%v", rep, err)
	}

	if _, err := g.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "ro-buy-part-excess",
		Symbol:        "ETHUSDT",
		Market:        instrument.MarketCryptoPerp,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFGTC,
		Qty:           qHalf,
		LimitPrice:    px2000,
		ReduceOnly:    true,
		ApprovalEpoch: g.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrReduceOnlyViolation) {
		t.Fatalf("expected ErrReduceOnlyViolation when working buy consumes remaining short exposure, got %v", err)
	}

	if _, err := g.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "ro-sell-on-short",
		Symbol:        "ETHUSDT",
		Market:        instrument.MarketCryptoPerp,
		Side:          ledger.SideSell,
		Type:          OrderLimit,
		TIF:           TIFGTC,
		Qty:           qQuarter,
		LimitPrice:    px2000,
		ReduceOnly:    true,
		ApprovalEpoch: g.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrReduceOnlyViolation) {
		t.Fatalf("expected ErrReduceOnlyViolation for reduce-only sell on short perp, got %v", err)
	}

	q10, _ := fixed.QtyFromInt(10)
	q5, _ := fixed.QtyFromInt(5)
	local.ShortPositions = map[string]*ledger.ShortPosition{
		"005930": {Symbol: "005930", Qty: q10},
	}
	if rep, err := g.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "ro-cover-spot-short",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderMarket,
		TIF:           TIFDay,
		Qty:           q5,
		ExpectedPrice: px2000,
		ReduceOnly:    true,
		ApprovalEpoch: g.CurrentHaltEpoch(),
	}); err != nil || rep.State != StateAcked {
		t.Fatalf("reduce-only buy cover on spot short failed: rep=%+v err=%v", rep, err)
	}
}

func TestCurrencyAwareOrderNotionalCap(t *testing.T) {
	usdCap, _ := fixed.NewNotional(5_000 * fixed.Scale)
	krwCap, _ := fixed.NewNotional(10_000_000 * fixed.Scale)
	dailyCap, _ := fixed.NewNotional(20_000_000 * fixed.Scale)
	fx1400, _ := fixed.PriceFromInt(1_400)

	liveFlags := LiveSafetyFlags{
		Mode:            ModeLive,
		ConfirmLive:     true,
		MaxDailyLossKRW: dailyCap,
		MaxOrderNotionalByCurrency: map[ledger.Currency]fixed.Notional{
			ledger.CurrencyUSD: usdCap,
		},
		StrategyName:    "us_live_strat",
		AllowUnverified: true,
	}
	if err := liveFlags.Validate(); err != nil {
		t.Fatalf("live flags with MaxOrderNotionalByCurrency must validate: %v", err)
	}

	port := &stubMultiVenuePort{mode: ModePaper}
	gUSD, err := NewGuardedExecutor(port, LiveSafetyFlags{
		Mode: ModePaper,
		MaxOrderNotionalByCurrency: map[ledger.Currency]fixed.Notional{
			ledger.CurrencyUSD: usdCap,
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	local := ledger.New(fixed.NewCash(100_000_000*fixed.Scale), ledger.AccountingFIFO)
	px1000, _ := fixed.PriceFromInt(1_000)
	q6, _ := fixed.QtyFromInt(6)
	q4, _ := fixed.QtyFromInt(4)

	if _, err := gUSD.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "usd-over",
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           q6,
		LimitPrice:    px1000,
		ApprovalEpoch: gUSD.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrOrderNotionalCap) {
		t.Fatalf("expected ErrOrderNotionalCap for 6000 USD > 5000 USD cap, got %v", err)
	}
	if _, err := gUSD.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "usd-ok",
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           q4,
		LimitPrice:    px1000,
		ApprovalEpoch: gUSD.CurrentHaltEpoch(),
	}); err != nil {
		t.Fatalf("expected 4000 USD <= 5000 USD cap to pass, got %v", err)
	}

	gFX, err := NewGuardedExecutor(port, LiveSafetyFlags{
		Mode:        ModePaper,
		MaxOrderKRW: krwCap,
		FXRatesToBase: map[ledger.Currency]fixed.Price{
			ledger.CurrencyUSD: fx1400,
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	q8, _ := fixed.QtyFromInt(8)
	if _, err := gFX.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "fx-over",
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           q8,
		LimitPrice:    px1000,
		ApprovalEpoch: gFX.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrOrderNotionalCap) {
		t.Fatalf("expected 8000 USD * 1400 = 11.2M KRW > 10M KRW cap to fail, got %v", err)
	}
	if _, err := gFX.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "fx-missing-usdt",
		Symbol:        "BTCUSDT",
		Market:        instrument.MarketCryptoSpot,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFGTC,
		Qty:           q4,
		LimitPrice:    px1000,
		ApprovalEpoch: gFX.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrOrderNotionalCap) || !strings.Contains(err.Error(), "missing FX rate") {
		t.Fatalf("expected missing FX rate fail-closed ErrOrderNotionalCap, got %v", err)
	}
	gUSDT, err := NewGuardedExecutor(port, LiveSafetyFlags{
		Mode:          ModePaper,
		MaxOrderKRW:   krwCap,
		FXRatesToBase: map[ledger.Currency]fixed.Price{ledger.CurrencyUSDT: fx1400},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gUSDT.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "fx-usdt-ok",
		Symbol:        "BTCUSDT",
		Market:        instrument.MarketCryptoSpot,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFGTC,
		Qty:           q4,
		LimitPrice:    px1000,
		ApprovalEpoch: gUSDT.CurrentHaltEpoch(),
	}); err != nil {
		t.Fatalf("expected flag rate 4000*1400=5.6M <= 10M KRW to pass, got %v", err)
	}
}

func TestModeLiveCurrencyCapRejectsUncappedCurrencies(t *testing.T) {
	usdCap, _ := fixed.NewNotional(5_000 * fixed.Scale)
	dailyCap, _ := fixed.NewNotional(20_000_000 * fixed.Scale)
	initKRW, _ := fixed.CashFromInt(100_000_000)
	local := ledger.New(initKRW, ledger.AccountingFIFO)
	px1000, _ := fixed.PriceFromInt(1_000)
	q1, _ := fixed.QtyFromInt(1)

	livePort := &stubMultiVenuePort{
		mode: ModeLive,
		account: AccountState{
			Cash: initKRW,
		},
	}
	gLive, err := NewGuardedExecutor(livePort, LiveSafetyFlags{
		Mode:            ModeLive,
		ConfirmLive:     true,
		MaxDailyLossKRW: dailyCap,
		MaxOrderNotionalByCurrency: map[ledger.Currency]fixed.Notional{
			ledger.CurrencyUSD: usdCap,
		},
		StrategyName:    "us_live_strat",
		AllowUnverified: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := gLive.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatal(err)
	}

	if _, err := gLive.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "live-usd-ok",
		Symbol:        "AAPL",
		Market:        instrument.MarketUS,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           q1,
		LimitPrice:    px1000,
		ApprovalEpoch: gLive.CurrentHaltEpoch(),
	}); err != nil {
		t.Fatalf("expected capped USD live order to pass, got %v", err)
	}

	if _, err := gLive.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "live-krw-uncapped",
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFDay,
		Qty:           q1,
		LimitPrice:    px1000,
		ApprovalEpoch: gLive.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrOrderNotionalCap) {
		t.Fatalf("expected uncapped KRW live order to fail ErrOrderNotionalCap, got %v", err)
	}

	if _, err := gLive.Dispatch(context.Background(), local, OrderRequest{
		ClientOrderID: "live-usdt-uncapped",
		Symbol:        "BTCUSDT",
		Market:        instrument.MarketCryptoSpot,
		Side:          ledger.SideBuy,
		Type:          OrderLimit,
		TIF:           TIFGTC,
		Qty:           q1,
		LimitPrice:    px1000,
		ApprovalEpoch: gLive.CurrentHaltEpoch(),
	}); !errors.Is(err, ErrOrderNotionalCap) {
		t.Fatalf("expected uncapped USDT live order to fail ErrOrderNotionalCap, got %v", err)
	}
}

func TestReconcileMultiCurrencyAndSignedPositions(t *testing.T) {
	initKRW, _ := fixed.CashFromInt(10_000_000)
	local := ledger.New(initKRW, ledger.AccountingFIFO)
	if err := local.DepositCurrency(ledger.CurrencyUSD, fixed.NewCash(5_000*fixed.Scale)); err != nil {
		t.Fatal(err)
	}
	if err := local.RegisterContract(ledger.ContractSpec{
		Symbol:               "BTCUSDT",
		QuoteCurrency:        ledger.CurrencyUSDT,
		Multiplier:           fixed.NewRatio(fixed.Scale),
		InitialMarginBps:     fixed.NewBps(1000),
		MaintenanceMarginBps: fixed.NewBps(500),
		IsPerpetual:          true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := local.DepositCurrency(ledger.CurrencyUSDT, fixed.NewCash(2_000*fixed.Scale)); err != nil {
		t.Fatal(err)
	}
	px50k, _ := fixed.PriceFromInt(50_000)
	qShort, _ := fixed.NewQty(fixed.Scale / 5)
	if err := local.ApplyDerivFill(ledger.DerivFillEvent{
		Date:   timeline.MakeDate(2024, time.May, 2),
		Symbol: "BTCUSDT",
		Side:   ledger.SideSell,
		Qty:    qShort,
		Price:  px50k,
	}); err != nil {
		t.Fatal(err)
	}

	matchingRemote := AccountState{
		Cash: initKRW,
		CurrencyCash: map[ledger.Currency]fixed.Cash{
			ledger.CurrencyKRW:  initKRW,
			ledger.CurrencyUSD:  fixed.NewCash(5_000 * fixed.Scale),
			ledger.CurrencyUSDT: local.CashOf(ledger.CurrencyUSDT),
		},
		SignedPositions: map[string]fixed.SignedQty{
			"BTCUSDT": fixed.NewSignedQty(-qShort.Ticks()),
		},
	}
	port := &stubMultiVenuePort{mode: ModeLive, account: matchingRemote}
	maxOrd, _ := fixed.NewNotional(10_000_000 * fixed.Scale)
	maxLoss, _ := fixed.NewNotional(20_000_000 * fixed.Scale)
	g, err := NewGuardedExecutor(port, LiveSafetyFlags{
		Mode:            ModeLive,
		ConfirmLive:     true,
		MaxOrderKRW:     maxOrd,
		MaxDailyLossKRW: maxLoss,
		StrategyName:    "multi_ccy_perp",
		AllowUnverified: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Reconcile(context.Background(), local, 0); err != nil {
		t.Fatalf("multi-currency & signed position Reconcile failed: %v", err)
	}

	port.account.CurrencyCash[ledger.CurrencyUSD] = fixed.NewCash(4_900 * fixed.Scale)
	if err := g.Reconcile(context.Background(), local, 0); !errors.Is(err, ErrReconcileMismatch) || !strings.Contains(err.Error(), "cash[USD]") {
		t.Fatalf("expected cash[USD] ErrReconcileMismatch, got %v", err)
	}

	port.account.CurrencyCash[ledger.CurrencyUSD] = fixed.NewCash(5_000 * fixed.Scale)
	port.account.SignedPositions["BTCUSDT"] = fixed.NewSignedQty(qShort.Ticks())
	if err := g.Reconcile(context.Background(), local, 0); !errors.Is(err, ErrReconcileMismatch) || !strings.Contains(err.Error(), "BTCUSDT qty") {
		t.Fatalf("expected signed position sign mismatch ErrReconcileMismatch, got %v", err)
	}
}
