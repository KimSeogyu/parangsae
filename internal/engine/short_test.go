package engine

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type scriptedStrat struct {
	name string
	fn   func(ctx *CausalContext) ([]execution.OrderRequest, error)
}

func (s *scriptedStrat) Name() string { return s.name }
func (s *scriptedStrat) OnDecision(ctx *CausalContext) ([]execution.OrderRequest, error) {
	return s.fn(ctx)
}

func TestWave9ShortUptickCollateralMaturityAndIdleCash(t *testing.T) {
	d0 := timeline.MakeDate(2026, time.April, 1)
	d1 := timeline.MakeDate(2026, time.April, 2)
	d2 := timeline.MakeDate(2026, time.April, 3)
	d3 := timeline.MakeDate(2026, time.April, 6)
	d4 := timeline.MakeDate(2026, time.April, 15)

	p := func(v int64) fixed.Price { x, _ := fixed.PriceFromInt(v); return x }
	q := func(v int64) fixed.Qty { x, _ := fixed.QtyFromInt(v); return x }
	mkBar := func(sym string, d timeline.Date, open, high, low, closePx, prevClose int64) timeline.Fact {
		bar := pit.MarketBar{
			Symbol:      sym,
			Market:      instrument.MarketKRXKOSPI,
			Date:        d,
			RawOpen:     p(open),
			RawHigh:     p(high),
			RawLow:      p(low),
			RawClose:    p(closePx),
			PrevClose:   p(prevClose),
			Volume:      q(1_000_000),
			VerifiedRaw: true,
		}
		av := d.KSTMarketCloseMicros()
		return timeline.Fact{
			Kind:   timeline.FactBar,
			Symbol: sym,
			TS: timeline.Timestamps{
				Event:     timeline.NewEventTs(av),
				Available: timeline.NewAvailableTs(av),
				Received:  timeline.NewReceivedTs(av),
			},
			Payload: bar,
		}
	}

	facts := []timeline.Fact{
		mkBar("005930", d0, 50_000, 51_000, 49_500, 50_000, 50_000),
		mkBar("005930", d1, 49_000, 53_000, 48_500, 52_000, 50_000),
		mkBar("005930", d2, 50_000, 51_000, 47_000, 48_000, 50_000),
		mkBar("005930", d3, 48_000, 49_000, 47_000, 48_000, 48_000),
		mkBar("005930", d4, 47_000, 48_000, 46_000, 47_000, 48_000),
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}

	initCash, _ := fixed.CashFromInt(1_000_000)
	baseCfg := RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps:     fixed.NewBps(365),
		FillDelayBars:       1,
		AllowShort:          true,
		ShortCollateralBps:  fixed.NewBps(10_500),
		DefaultBorrowFeeBps: fixed.NewBps(365),
		ShortMaturityDays:   10,
	}

	strat := &scriptedStrat{
		name: "short_test",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			switch ctx.Date() {
			case d0:
				return []execution.OrderRequest{
					{ClientOrderID: "no-loc", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(10), Date: d0},
					{ClientOrderID: "downtick", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(10), LocateID: "NSDS-1", Date: d0},
					{ClientOrderID: "ro-none", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(1), ReduceOnly: true, Date: d0},
				}, nil
			case d1:
				return []execution.OrderRequest{
					{ClientOrderID: "uptick-ok", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(10), LocateID: "NSDS-1", Date: d1},
				}, nil
			case d2:
				return []execution.OrderRequest{
					{ClientOrderID: "ro-over", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(20), ReduceOnly: true, Date: d2},
					{ClientOrderID: "cover-part", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q(4), ReduceOnly: true, Date: d2},
				}, nil
			}
			return nil, nil
		},
	}

	res, err := Run(stream, strat, baseCfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := res.FinalLedger.VerifyConservation(res.Marks); err != nil {
		t.Fatalf("conservation failed: %v", err)
	}
	rej := make(map[string]string)
	for _, r := range res.RejectedOrders {
		rej[r.ClientOrderID] = r.Reason
	}
	if rej["no-loc"] != "locate_required" {
		t.Fatalf("expected locate_required, got %q (%+v)", rej["no-loc"], res.RejectedOrders)
	}
	if rej["downtick"] != "uptick_rule_violation" {
		t.Fatalf("expected uptick_rule_violation on RawOpen<PrevClose even when RawClose>PrevClose, got %q", rej["downtick"])
	}
	if rej["ro-none"] != "reduce_only_no_short" {
		t.Fatalf("expected reduce_only_no_short, got %q", rej["ro-none"])
	}
	if rej["ro-over"] != "reduce_only_exceeds_short" {
		t.Fatalf("expected reduce_only_exceeds_short, got %q", rej["ro-over"])
	}
	if len(res.Fills) != 3 {
		t.Fatalf("expected 3 fills (open 10, partial cover 4, auto-cover 6), got %d: %+v", len(res.Fills), res.Fills)
	}
	if res.Fills[2].Date != d4 || res.Fills[2].Qty != q(6) || res.Fills[2].Side != ledger.SideBuy {
		t.Fatalf("unexpected auto-cover fill: %+v", res.Fills[2])
	}
	if len(res.FinalLedger.ShortPositions) != 0 {
		t.Fatalf("expected all short positions auto-covered at maturity, got %+v", res.FinalLedger.ShortPositions)
	}
	if res.FinalLedger.BorrowFeesPaid.Ticks() <= 0 {
		t.Fatalf("expected positive BorrowFeesPaid, got %d", res.FinalLedger.BorrowFeesPaid.Ticks())
	}
	if len(res.TradePnLs) != 1 || !res.TradePnLs[0].Closed {
		t.Fatalf("expected 1 closed short TradePnL episode, got %+v", res.TradePnLs)
	}

	disabledCfg := baseCfg
	disabledCfg.AllowShort = false
	resDis, err := Run(stream, &scriptedStrat{
		name: "short_disabled_test",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d1 {
				return []execution.OrderRequest{
					{ClientOrderID: "try-short", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(10), LocateID: "NSDS-1", Date: d1},
				}, nil
			}
			return nil, nil
		},
	}, disabledCfg)
	if err != nil {
		t.Fatal(err)
	}
	foundDis := false
	for _, r := range resDis.RejectedOrders {
		if r.ClientOrderID == "try-short" && r.Reason == "short_disabled" {
			foundDis = true
		}
	}
	if !foundDis {
		t.Fatalf("expected short_disabled rejection, got %+v", resDis.RejectedOrders)
	}

	lowMarginCfg := baseCfg
	lowCash, _ := fixed.CashFromInt(50_000)
	lowMarginCfg.InitialCash = lowCash
	lowMarginCfg.ShortCollateralBps = fixed.NewBps(12_000)
	resLow, err := Run(stream, &scriptedStrat{
		name: "short_margin_test",
		fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
			if ctx.Date() == d1 {
				return []execution.OrderRequest{
					{ClientOrderID: "low-margin", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q(10), LocateID: "NSDS-1", Date: d1},
				}, nil
			}
			return nil, nil
		},
	}, lowMarginCfg)
	if err != nil {
		t.Fatal(err)
	}
	foundMargin := false
	for _, r := range resLow.RejectedOrders {
		if r.ClientOrderID == "low-margin" && r.Reason == ledger.ErrInsufficientMargin.Error() {
			foundMargin = true
		}
	}
	if !foundMargin {
		t.Fatalf("expected ErrInsufficientMargin rejection, got %+v", resLow.RejectedOrders)
	}

	ledShort := ledger.New(initCash, ledger.AccountingFIFO)
	if err := ledShort.ApplyFill(ledger.FillEvent{
		Date: d0, SettleDate: d0, Symbol: "005930", Side: ledger.SideSell, Qty: q(20), Price: p(50_000),
		AllowShort: true, LocateID: "NSDS-1", MaturityDays: 90,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledShort.AccrueIdleCashInterest(fixed.NewBps(365), 10); err != nil {
		t.Fatal(err)
	}
	if want := int64(1_000 * fixed.Scale); ledShort.InterestEarned.Ticks() != want {
		t.Fatalf("idle cash interest must exclude locked short proceeds: got %d want %d", ledShort.InterestEarned.Ticks(), want)
	}
}
