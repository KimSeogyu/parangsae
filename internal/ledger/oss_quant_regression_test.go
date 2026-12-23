package ledger

import (
	"errors"
	"math"
	"math/big"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestOSSZipline332AndPR350ReverseSplitCILAndShort(t *testing.T) {
	d1 := timeline.MakeDate(2025, time.May, 30)
	d2 := timeline.MakeDate(2025, time.June, 2)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	initCash, _ := fixed.CashFromInt(10_000)

	for _, mode := range []LotAccounting{AccountingFIFO, AccountingAvgCost} {
		ledLong := New(initCash, mode)
		if err := ledLong.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "MULN", Side: SideBuy, Qty: q(90), Price: p(1)}); err != nil {
			t.Fatal(err)
		}
		if err := ledLong.ApplyCorpAction(CorpAction{
			Date: d2, Symbol: "MULN", Market: instrument.MarketUS, Kind: CorpSplit, Num: 1, Den: 100, CashPerShare: p(40),
		}); err != nil {
			t.Fatal(err)
		}
		if _, exists := ledLong.Positions["MULN"]; exists {
			t.Fatalf("mode=%d: expected zero-share long position deleted after 1:100 reverse split", mode)
		}
		if ledLong.Cash.Ticks() != (10_000-90+36)*fixed.Scale {
			t.Fatalf("mode=%d: long CIL cash=%d want %d", mode, ledLong.Cash.Ticks(), (10_000-90+36)*fixed.Scale)
		}
		if ledLong.RealizedPnL.Ticks() != -54*fixed.Scale {
			t.Fatalf("mode=%d: long CIL realized=%d want %d", mode, ledLong.RealizedPnL.Ticks(), -54*fixed.Scale)
		}
		if err := ledLong.VerifyConservation(map[string]fixed.Price{}); err != nil {
			t.Fatalf("mode=%d: conservation failed: %v", mode, err)
		}
	}

	ledShort90 := New(initCash, AccountingFIFO)
	if err := ledShort90.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "MULN", Side: SideSell, Qty: q(90), Price: p(1),
		AllowShort: true, LocateID: "NSDS-MULN", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	cashBefore90 := ledShort90.Cash.Ticks()
	if err := ledShort90.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "MULN", Market: instrument.MarketUS, Kind: CorpSplit, Num: 1, Den: 100, CashPerShare: p(40),
	}); err != nil {
		t.Fatal(err)
	}
	if _, exists := ledShort90.ShortPositions["MULN"]; exists {
		t.Fatalf("expected short -90 truncated toward zero to 0 and deleted after 1:100 reverse split")
	}
	if ledShort90.Cash.Ticks()-cashBefore90 != -36*fixed.Scale {
		t.Fatalf("short -90 CIL debit delta=%d want %d", ledShort90.Cash.Ticks()-cashBefore90, -36*fixed.Scale)
	}
	if ledShort90.RealizedPnL.Ticks() != 54*fixed.Scale {
		t.Fatalf("short -90 CIL realized=%d want %d", ledShort90.RealizedPnL.Ticks(), 54*fixed.Scale)
	}
	if err := ledShort90.VerifyConservation(map[string]fixed.Price{}); err != nil {
		t.Fatalf("short -90 conservation failed: %v", err)
	}

	ledShort150 := New(initCash, AccountingFIFO)
	if err := ledShort150.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "MULN", Side: SideSell, Qty: q(150), Price: p(1),
		AllowShort: true, LocateID: "NSDS-MULN", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	cashBefore150 := ledShort150.Cash.Ticks()
	if err := ledShort150.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "MULN", Market: instrument.MarketUS, Kind: CorpSplit, Num: 1, Den: 100, CashPerShare: p(40),
	}); err != nil {
		t.Fatal(err)
	}
	sp := ledShort150.ShortPositions["MULN"]
	if sp == nil || sp.Qty != q(1) || sp.ProceedsBasisTicks != 100*fixed.Scale {
		t.Fatalf("short -150 post-split=%+v want qty=1 basis=%d", sp, 100*fixed.Scale)
	}
	if ledShort150.Cash.Ticks()-cashBefore150 != -20*fixed.Scale {
		t.Fatalf("short -150 CIL debit delta=%d want %d", ledShort150.Cash.Ticks()-cashBefore150, -20*fixed.Scale)
	}
	if ledShort150.RealizedPnL.Ticks() != 30*fixed.Scale {
		t.Fatalf("short -150 CIL realized=%d want %d", ledShort150.RealizedPnL.Ticks(), 30*fixed.Scale)
	}
	if err := ledShort150.VerifyConservation(map[string]fixed.Price{"MULN": p(40)}); err != nil {
		t.Fatalf("short -150 conservation failed: %v", err)
	}

	snapCash := ledShort150.Cash
	if err := ledShort150.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "MULN", Market: instrument.MarketUS, Kind: CorpSplit, Num: 1, Den: 2,
	}); !errors.Is(err, ErrInvalidAction) {
		t.Fatalf("expected ErrInvalidAction when fractional short reverse split omits CIL price, got %v", err)
	}
	if ledShort150.Cash != snapCash || ledShort150.ShortPositions["MULN"].Qty != q(1) {
		t.Fatalf("expected exact rollback after rejected short split")
	}
}

func TestOSSZiplinePR336ExactStockDividendNoFloatULP(t *testing.T) {
	d1 := timeline.MakeDate(2025, time.June, 2)
	d2 := timeline.MakeDate(2025, time.June, 3)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	div29, err := fixed.NewPrice(29_000_000)
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(100_000)

	led := New(initCash, AccountingFIFO)
	if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "AAPL", Side: SideBuy, Qty: q(100), Price: p(50)}); err != nil {
		t.Fatal(err)
	}
	if err := led.ApplyCorpAction(CorpAction{Date: d2, Symbol: "AAPL", Market: instrument.MarketUS, Kind: CorpCashDividend, CashPerShare: div29}); err != nil {
		t.Fatal(err)
	}
	if led.DividendsEarned.Ticks() != 29*fixed.Scale {
		t.Fatalf("100 * 0.29 dividend=%d want exact %d", led.DividendsEarned.Ticks(), 29*fixed.Scale)
	}
	if err := led.ApplyCorpAction(CorpAction{Date: d2, Symbol: "AAPL", Market: instrument.MarketUS, Kind: CorpSplit, Num: 129, Den: 100}); err != nil {
		t.Fatal(err)
	}
	if led.Positions["AAPL"].Qty != q(129) {
		t.Fatalf("100 * 1.29 stock dividend qty=%d want exact %d", led.Positions["AAPL"].Qty.Ticks(), q(129).Ticks())
	}
	if err := led.VerifyConservation(map[string]fixed.Price{"AAPL": p(40)}); err != nil {
		t.Fatal(err)
	}

	ledShort := New(initCash, AccountingFIFO)
	if err := ledShort.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "MSFT", Side: SideSell, Qty: q(100), Price: p(50),
		AllowShort: true, LocateID: "NSDS-DIV", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledShort.ApplyCorpAction(CorpAction{Date: d2, Symbol: "MSFT", Market: instrument.MarketUS, Kind: CorpCashDividend, CashPerShare: div29}); err != nil {
		t.Fatal(err)
	}
	if ledShort.DivCompPaid.Ticks() != 29*fixed.Scale {
		t.Fatalf("short 100 * 0.29 dividend compensation=%d want exact %d", ledShort.DivCompPaid.Ticks(), 29*fixed.Scale)
	}
	if err := ledShort.ApplyCorpAction(CorpAction{Date: d2, Symbol: "MSFT", Market: instrument.MarketUS, Kind: CorpSplit, Num: 129, Den: 100}); err != nil {
		t.Fatal(err)
	}
	if ledShort.ShortPositions["MSFT"].Qty != q(129) {
		t.Fatalf("short 100 * 1.29 stock dividend qty=%d want exact %d", ledShort.ShortPositions["MSFT"].Qty.Ticks(), q(129).Ticks())
	}
	if err := ledShort.VerifyConservation(map[string]fixed.Price{"MSFT": p(40)}); err != nil {
		t.Fatal(err)
	}

	ledShortFrac := New(initCash, AccountingFIFO)
	if err := ledShortFrac.ApplyFill(FillEvent{
		Date: d1, SettleDate: d1, Symbol: "IBM", Side: SideSell, Qty: q(3), Price: p(100),
		AllowShort: true, LocateID: "NSDS-FRAC", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledShortFrac.ApplyCorpAction(CorpAction{Date: d2, Symbol: "IBM", Market: instrument.MarketUS, Kind: CorpSplit, Num: 129, Den: 100, CashPerShare: p(100)}); err != nil {
		t.Fatal(err)
	}
	if ledShortFrac.ShortPositions["IBM"].Qty != q(3) {
		t.Fatalf("short 3 * 1.29 must truncate toward zero to 3 shares, got %d", ledShortFrac.ShortPositions["IBM"].Qty.Ticks())
	}
	if err := ledShortFrac.VerifyConservation(map[string]fixed.Price{"IBM": p(100)}); err != nil {
		t.Fatal(err)
	}
}

func TestOSSNautilus3867And4165ExactBalanceAndLargeUnits(t *testing.T) {
	if _, err := fixed.ParseDecimal("10.000000035"); !errors.Is(err, fixed.ErrInvalidText) {
		t.Fatalf("expected ErrInvalidText for 9-decimal input 10.000000035 (no independent rounding), got %v", err)
	}
	if _, err := fixed.ParseDecimal("0.000000035"); !errors.Is(err, fixed.ErrInvalidText) {
		t.Fatalf("expected ErrInvalidText for 9-decimal input 0.000000035 (no independent rounding), got %v", err)
	}
	dLock := timeline.MakeDate(2026, time.May, 4)
	pxLock, _ := fixed.PriceFromInt(1_000)
	qty7, _ := fixed.QtyFromInt(7)
	cashLock, _ := fixed.CashFromInt(100_000)
	ledLock := New(cashLock, AccountingFIFO)
	if err := ledLock.ApplyFill(FillEvent{Date: dLock, SettleDate: dLock, Symbol: "005930", Side: SideBuy, Qty: qty7, Price: pxLock}); err != nil {
		t.Fatal(err)
	}
	if err := ledLock.ApplyCorpAction(CorpAction{Date: dLock, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpAppraisalLock, Num: 1, Den: 3}); err != nil {
		t.Fatal(err)
	}
	pos := ledLock.Positions["005930"]
	unlocked := ledLock.UnlockedQty("005930")
	if unlocked.Ticks()+pos.LockedQty.Ticks() != pos.Qty.Ticks() || pos.LockedQty.Ticks() != 2*fixed.Scale || unlocked.Ticks() != 5*fixed.Scale {
		t.Fatalf("nautilus #3867 exact qty partition violated: total=%d locked=%d unlocked=%d", pos.Qty.Ticks(), pos.LockedQty.Ticks(), unlocked.Ticks())
	}
	if err := ledLock.VerifyConservation(map[string]fixed.Price{"005930": pxLock}); err != nil {
		t.Fatal(err)
	}

	d1 := timeline.MakeDate(2026, time.May, 4)
	d2 := timeline.MakeDate(2026, time.May, 5)
	initTicks, err := fixed.ParseDecimal("100000000.85965000")
	if err != nil {
		t.Fatal(err)
	}
	if initTicks <= (1 << 53) {
		t.Fatalf("expected raw ticks > 2^53 to exercise nautilus #4165 regime, got %d", initTicks)
	}
	feeTicks, err := fixed.ParseDecimal("2.08170334")
	if err != nil {
		t.Fatal(err)
	}
	fee, err := fixed.NewNotional(feeTicks)
	if err != nil {
		t.Fatal(err)
	}
	px1, _ := fixed.PriceFromInt(100)
	px2, _ := fixed.PriceFromInt(101)
	qty, _ := fixed.QtyFromInt(10)

	led := New(fixed.NewCash(initTicks), AccountingFIFO)
	if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "USDT", Side: SideBuy, Qty: qty, Price: px1, Fee: fee}); err != nil {
		t.Fatal(err)
	}
	if err := led.ApplyFill(FillEvent{Date: d2, SettleDate: d2, Symbol: "USDT", Side: SideSell, Qty: qty, Price: px2, Fee: fee}); err != nil {
		t.Fatal(err)
	}
	wantCash := initTicks + 10*fixed.Scale - 2*feeTicks
	if led.Cash.Ticks() != wantCash {
		t.Fatalf("nautilus #4165 large-unit drift: got=%d want=%d diff=%d", led.Cash.Ticks(), wantCash, led.Cash.Ticks()-wantCash)
	}
	if err := led.VerifyConservation(map[string]fixed.Price{}); err != nil {
		t.Fatal(err)
	}
}

func TestOSSNautilus5493AndBacktrader416RepeatedEqualPnLAndDust(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.May, 4)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	n := func(v int64) fixed.Notional { x, _ := fixed.NotionalFromInt(v); return x }
	initCash, _ := fixed.CashFromInt(10_000)

	led := New(initCash, AccountingFIFO)
	for cycle := 0; cycle < 2; cycle++ {
		if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q(10), Price: p(100), Fee: n(5)}); err != nil {
			t.Fatal(err)
		}
		if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideSell, Qty: q(10), Price: p(110), Fee: n(5)}); err != nil {
			t.Fatal(err)
		}
	}
	if led.RealizedPnL.Ticks() != 200*fixed.Scale {
		t.Fatalf("nautilus #5493 dropped equal realized PnL cycle: got=%d want=%d", led.RealizedPnL.Ticks(), 200*fixed.Scale)
	}
	if led.FeesPaid.Ticks() != 20*fixed.Scale {
		t.Fatalf("fees=%d want=%d", led.FeesPaid.Ticks(), 20*fixed.Scale)
	}
	if led.Cash.Ticks() != (10_000+200-20)*fixed.Scale {
		t.Fatalf("cash=%d want=%d", led.Cash.Ticks(), (10_000+200-20)*fixed.Scale)
	}
	if err := led.VerifyConservation(map[string]fixed.Price{}); err != nil {
		t.Fatal(err)
	}

	ledZero := New(initCash, AccountingFIFO)
	for cycle := 0; cycle < 3; cycle++ {
		if err := ledZero.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q(10), Price: p(100), Fee: n(3)}); err != nil {
			t.Fatal(err)
		}
		if err := ledZero.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideSell, Qty: q(10), Price: p(100), Fee: n(3)}); err != nil {
			t.Fatal(err)
		}
	}
	if ledZero.RealizedPnL.Ticks() != 0 || ledZero.FeesPaid.Ticks() != 18*fixed.Scale || len(ledZero.Positions) != 0 {
		t.Fatalf("zero-PnL repeated cycles drifted: pnl=%d fees=%d pos=%d", ledZero.RealizedPnL.Ticks(), ledZero.FeesPaid.Ticks(), len(ledZero.Positions))
	}

	q01, _ := fixed.NewQty(10_000_000)
	q02, _ := fixed.NewQty(20_000_000)
	q03, _ := fixed.NewQty(30_000_000)
	ledDust := New(initCash, AccountingFIFO)
	for _, fill := range []FillEvent{
		{Date: d1, SettleDate: d1, Symbol: "BTC", Side: SideBuy, Qty: q01, Price: p(100)},
		{Date: d1, SettleDate: d1, Symbol: "BTC", Side: SideBuy, Qty: q02, Price: p(100)},
		{Date: d1, SettleDate: d1, Symbol: "BTC", Side: SideSell, Qty: q03, Price: p(100)},
	} {
		if err := ledDust.ApplyFill(fill); err != nil {
			t.Fatal(err)
		}
	}
	if _, exists := ledDust.Positions["BTC"]; exists {
		t.Fatalf("backtrader PR #416 residual float dust left open position: %+v", ledDust.Positions["BTC"])
	}
	if err := ledDust.VerifyConservation(map[string]fixed.Price{}); err != nil {
		t.Fatal(err)
	}
}

func TestOSSHummingbot8099And8640SingleFeeAndResidualFillConservation(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.May, 4)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	nTicks := func(v int64) fixed.Notional { x, _ := fixed.NewNotional(v); return x }
	qTiny, _ := fixed.NewQty(1)
	qTen, _ := fixed.QtyFromInt(10)
	initCash, _ := fixed.CashFromInt(50_000)

	led := New(initCash, AccountingFIFO)
	if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "ETH", Side: SideBuy, Qty: qTen, Price: p(1_000), Fee: nTicks(123_456_789)}); err != nil {
		t.Fatal(err)
	}
	if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "ETH", Side: SideBuy, Qty: qTiny, Price: p(1_000), Fee: nTicks(7)}); err != nil {
		t.Fatal(err)
	}
	if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "ETH", Side: SideSell, Qty: qTen, Price: p(1_100), Fee: nTicks(234_567_890), Tax: nTicks(55_000_000)}); err != nil {
		t.Fatal(err)
	}
	marks := map[string]fixed.Price{"ETH": p(1_150)}
	eq, err := led.Equity(marks)
	if err != nil {
		t.Fatal(err)
	}
	deltaEq := new(big.Rat).SetInt64(eq.Ticks() - initCash.Ticks())
	ethVal, err := fixed.CalcNotional(p(1_150), led.Positions["ETH"].Qty)
	if err != nil {
		t.Fatal(err)
	}
	gross := new(big.Rat).SetInt64(led.RealizedPnL.Ticks() + (ethVal.Ticks() - led.Positions["ETH"].CostBasisTicks))
	feesTaxes := new(big.Rat).SetInt64(led.FeesPaid.Ticks() + led.TaxesPaid.Ticks())
	rhs := new(big.Rat).Sub(gross, feesTaxes)
	if deltaEq.Cmp(rhs) != 0 {
		t.Fatalf("hummingbot #8099/#8640 exact single-fee identity failed: deltaEq=%s rhs=%s", deltaEq.RatString(), rhs.RatString())
	}
	if led.FeesPaid.Ticks() != 123_456_789+7+234_567_890 {
		t.Fatalf("residual fill fee dropped: got=%d", led.FeesPaid.Ticks())
	}
	if err := led.VerifyConservation(marks); err != nil {
		t.Fatal(err)
	}
}

func TestOSSRustDecimal181AndShopspring472MinInt64AndRemainder(t *testing.T) {
	if _, err := fixed.NewSignedQty(math.MinInt64).Abs(); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected ErrOverflow on SignedQty(MinInt64).Abs(), got %v", err)
	}
	if _, err := fixed.CheckedMul(math.MinInt64, -1); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected ErrOverflow on CheckedMul(MinInt64, -1), got %v", err)
	}
	if _, err := fixed.CheckedSub(0, math.MinInt64); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected ErrOverflow on CheckedSub(0, MinInt64), got %v", err)
	}
	if _, err := fixed.CheckedAdd(math.MaxInt64, 1); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected ErrOverflow on CheckedAdd(MaxInt64, 1), got %v", err)
	}
	if _, err := fixed.MulDivTrunc(math.MinInt64, 1, -1); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected ErrOverflow on MulDivTrunc(MinInt64, 1, -1), got %v", err)
	}
	if _, err := fixed.MulDivFloor(math.MinInt64, 1, -1); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected ErrOverflow on MulDivFloor(MinInt64, 1, -1), got %v", err)
	}
	if _, err := fixed.MulDivCeil(math.MinInt64, 1, -1); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("expected ErrOverflow on MulDivCeil(MinInt64, 1, -1), got %v", err)
	}
	if got, err := fixed.MulDivFloor(math.MinInt64, 1, 1); err != nil || got != math.MinInt64 {
		t.Fatalf("MulDivFloor(MinInt64, 1, 1)=(%d, %v)", got, err)
	}
	if _, err := fixed.MulDivFloor(1, 1, 0); !errors.Is(err, fixed.ErrDivByZero) {
		t.Fatalf("expected ErrDivByZero, got %v", err)
	}
	minTicks, err := fixed.ParseDecimal("-92233720368.54775808")
	if err != nil || minTicks != math.MinInt64 {
		t.Fatalf("ParseDecimal(MinInt64)=(%d, %v)", minTicks, err)
	}
	if s := fixed.FormatDecimal(math.MinInt64); s != "-92233720368.54775808" {
		t.Fatalf("FormatDecimal(MinInt64)=%q", s)
	}
	for _, over := range []string{"92233720368.54775808", "-92233720368.54775809"} {
		if _, err := fixed.ParseDecimal(over); !errors.Is(err, fixed.ErrOverflow) {
			t.Fatalf("expected ErrOverflow for %q, got %v", over, err)
		}
	}
	if _, err := fixed.ParseDecimal("1.000000001"); !errors.Is(err, fixed.ErrInvalidText) {
		t.Fatalf("expected ErrInvalidText for >8 decimals (never silent round), got %v", err)
	}

	vectors := [][3]int64{
		{math.MaxInt64, math.MaxInt64 - 1, math.MaxInt64},
		{math.MinInt64 + 1, math.MaxInt64, math.MaxInt64 - 1},
		{-7, 3, 2},
		{7, -3, 2},
		{math.MaxInt64, int64(math.MaxInt32) + 17, int64(math.MaxInt32) + 19},
	}
	for _, v := range vectors {
		a, b, d := v[0], v[1], v[2]
		prod := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
		bigD := big.NewInt(d)
		wantQ, wantR := new(big.Int).QuoRem(prod, bigD, new(big.Int))
		gotQ, err := fixed.MulDivTrunc(a, b, d)
		if err != nil {
			t.Fatalf("MulDivTrunc(%d,%d,%d) err=%v", a, b, d, err)
		}
		if gotQ != wantQ.Int64() {
			t.Fatalf("MulDivTrunc(%d,%d,%d)=%d want %s (rem=%s)", a, b, d, gotQ, wantQ.String(), wantR.String())
		}
	}
}

func TestOSSSpecialCATenderAppraisalSpinOffFlipAndShortProceeds(t *testing.T) {
	d1 := timeline.MakeDate(2026, time.May, 4)
	d2 := timeline.MakeDate(2026, time.May, 6)
	d3 := timeline.MakeDate(2026, time.May, 8)
	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	n := func(v int64) fixed.Notional { x, _ := fixed.NotionalFromInt(v); return x }
	initCash, _ := fixed.CashFromInt(10_000_000)

	led := New(initCash, AccountingFIFO)
	if err := led.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "005930", Side: SideBuy, Qty: q(10), Price: p(50_000)}); err != nil {
		t.Fatal(err)
	}
	if err := led.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpTenderProRata, Num: 1, Den: 3, CashPerShare: p(60_000), TaxBps: fixed.NewBps(35),
	}); err != nil {
		t.Fatal(err)
	}
	if led.Positions["005930"].Qty != q(7) {
		t.Fatalf("tender 1/3 of 10 must accept 3 whole shares leaving 7, got %d", led.Positions["005930"].Qty.Ticks())
	}
	if err := led.ApplyCorpAction(CorpAction{
		Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpAppraisalLock, Num: 1, Den: 2,
	}); err != nil {
		t.Fatal(err)
	}
	if led.Positions["005930"].LockedQty != q(3) {
		t.Fatalf("appraisal lock 1/2 of 7 must lock 3 whole shares, got %d", led.Positions["005930"].LockedQty.Ticks())
	}
	if err := led.ApplyFill(FillEvent{Date: d2, SettleDate: d2, Symbol: "005930", Side: SideSell, Qty: q(5), Price: p(55_000)}); !errors.Is(err, ErrSharesLocked) {
		t.Fatalf("expected ErrSharesLocked selling 5 with 3/7 locked, got %v", err)
	}
	if err := led.ApplyCorpAction(CorpAction{
		Date: d3, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpAppraisalSettle, CashPerShare: p(58_000), TaxBps: fixed.NewBps(20),
	}); err != nil {
		t.Fatal(err)
	}
	if led.Positions["005930"].Qty != q(4) || !led.Positions["005930"].LockedQty.IsZero() {
		t.Fatalf("expected 4 unlocked shares after appraisal settle, got %+v", led.Positions["005930"])
	}
	origBasis := led.Positions["005930"].CostBasisTicks
	if err := led.ApplyCorpAction(CorpAction{
		Date: d3, Symbol: "005930", Market: instrument.MarketKRXKOSPI, Kind: CorpSpinOff, Num: 1, Den: 2, EntitlementSymbol: "005930_SUB",
	}); err != nil {
		t.Fatal(err)
	}
	if led.Positions["005930"].Qty != q(2) || led.Positions["005930_SUB"].Qty != q(2) {
		t.Fatalf("spinoff qty mismatch: parent=%+v child=%+v", led.Positions["005930"], led.Positions["005930_SUB"])
	}
	if led.Positions["005930"].CostBasisTicks+led.Positions["005930_SUB"].CostBasisTicks != origBasis {
		t.Fatalf("spinoff basis mismatch")
	}
	if err := led.VerifyConservation(map[string]fixed.Price{"005930": p(40_000), "005930_SUB": p(20_000)}); err != nil {
		t.Fatal(err)
	}

	ledFlip := New(initCash, AccountingFIFO)
	if err := ledFlip.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "000660", Side: SideBuy, Qty: q(10), Price: p(100)}); err != nil {
		t.Fatal(err)
	}
	if err := ledFlip.ApplyFill(FillEvent{
		Date: d2, SettleDate: d3, Symbol: "000660", Side: SideSell, Qty: q(25), Price: p(110), Fee: n(25), Tax: n(50),
		AllowShort: true, LocateID: "NSDS-FLIP", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if _, hasLong := ledFlip.Positions["000660"]; hasLong {
		t.Fatalf("expected long leg closed on flip sell")
	}
	sp := ledFlip.ShortPositions["000660"]
	if sp == nil || sp.Qty != q(15) || sp.ProceedsBasisTicks != 1_650*fixed.Scale {
		t.Fatalf("expected short 15 @ 110 (basis 1650), got %+v", sp)
	}
	if ledFlip.RealizedPnL.Ticks() != 100*fixed.Scale || ledFlip.FeesPaid.Ticks() != 25*fixed.Scale || ledFlip.TaxesPaid.Ticks() != 50*fixed.Scale {
		t.Fatalf("flip accounting mismatch: pnl=%d fee=%d tax=%d", ledFlip.RealizedPnL.Ticks(), ledFlip.FeesPaid.Ticks(), ledFlip.TaxesPaid.Ticks())
	}
	freeCash := ledFlip.Cash.Ticks() - sp.ProceedsBasisTicks
	if err := ledFlip.AccrueIdleCashInterest(fixed.NewBps(365), 10); err != nil {
		t.Fatal(err)
	}
	wantInt, _ := fixed.MulDivFloor(freeCash, 365*10, fixed.BpsDenom*365)
	if ledFlip.InterestEarned.Ticks() != wantInt {
		t.Fatalf("vectorbt #187 short proceeds accrued idle interest: got=%d want=%d", ledFlip.InterestEarned.Ticks(), wantInt)
	}
	if err := ledFlip.VerifyConservation(map[string]fixed.Price{"000660": p(115)}); err != nil {
		t.Fatal(err)
	}

	maxFee, _ := fixed.NewNotional(math.MaxInt64)
	ledOvf := New(fixed.NewCash(100*fixed.Scale), AccountingFIFO)
	if err := ledOvf.ApplyFill(FillEvent{Date: d1, SettleDate: d1, Symbol: "OVF", Side: SideBuy, Qty: q(1), Price: p(100), Fee: maxFee}); err == nil {
		t.Fatalf("expected overflow/insufficient error on MaxInt64 fee")
	}
	if ledOvf.Cash.Ticks() != 100*fixed.Scale || len(ledOvf.Positions) != 0 || ledOvf.FeesPaid.Ticks() != 0 {
		t.Fatalf("nautilus overflow rollback violated: cash=%d pos=%d fees=%d", ledOvf.Cash.Ticks(), len(ledOvf.Positions), ledOvf.FeesPaid.Ticks())
	}
}
