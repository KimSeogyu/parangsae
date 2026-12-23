package main

import (
	"context"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wp8bFloorBroker struct {
	cashWon   int64
	positions map[string]int64
	orderAmt  map[string]int64
}

func wp8bFloorWon(amtWon, bps int64) int64 {
	return amtWon * bps / fixed.BpsDenom
}

func (b *wp8bFloorBroker) fill(odno string, side ledger.Side, qtyWhole, amtWon int64, tradeDate timeline.Date) {
	prev := b.orderAmt[odno]
	cum := prev + amtWon
	b.orderAmt[odno] = cum
	sched := instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI)
	if side == ledger.SideBuy {
		fee := wp8bFloorWon(cum, sched.BuyFeeBps.Int64()) - wp8bFloorWon(prev, sched.BuyFeeBps.Int64())
		b.cashWon -= amtWon + fee
		b.positions["005930"] += qtyWhole
		return
	}
	taxBps := sched.SellTaxBpsForMarket(instrument.MarketKRXKOSPI, instrument.AddKRXTradingDays(tradeDate, 2)).Int64()
	fee := wp8bFloorWon(cum, sched.SellFeeBps.Int64()) - wp8bFloorWon(prev, sched.SellFeeBps.Int64())
	tax := wp8bFloorWon(cum, taxBps) - wp8bFloorWon(prev, taxBps)
	b.cashWon += amtWon - fee - tax
	b.positions["005930"] -= qtyWhole
}

func TestWP8bL12SubWonFeesReconcileAtZeroToleranceAcrossRestarts(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	broker := &wp8bFloorBroker{cashWon: 50_000_000, positions: map[string]int64{}, orderAmt: map[string]int64{}}
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))

	dispatch := func(cid string, side ledger.Side, qty, expectedWon int64) string {
		t.Helper()
		kc := wp8bKISClient(t, v, f)
		led, _, err := loadLiveSnapshot(f.ledger)
		if err != nil {
			t.Fatal(err)
		}
		wal, err := execution.OpenWAL(f.wal)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = wal.Close() }()
		g, err := execution.NewGuardedExecutor(kc, execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal)
		if err != nil {
			t.Fatal(err)
		}
		return wp8bDispatchMarket(t, g, led, cid, side, qty, expectedWon).BrokerOrderID
	}
	restart := func(step string) {
		t.Helper()
		v.setAccount(broker.cashWon, broker.positions)
		rc, out := f.run(t, f.args(v))
		if rc != 0 {
			t.Fatalf("%s: restart with --cash-tolerance-krw=0 exit %d, want 0\n%s", step, rc, out)
		}
	}

	odnoA := dispatch("l12-buy-a", ledger.SideBuy, 7, 60_050)
	v.fillOrder(odnoA, 7, 420_350, 60_050)
	broker.fill(odnoA, ledger.SideBuy, 7, 420_350, today)
	restart("buy 7@60,050 (fee 84.07)")

	odnoB := dispatch("l12-buy-b", ledger.SideBuy, 2, 63_000)
	v.fillOrder(odnoB, 1, 63_000, 63_000)
	broker.fill(odnoB, ledger.SideBuy, 1, 63_000, today)
	restart("first slice 1@63,000 (fee 12.6)")
	v.fillOrder(odnoB, 2, 126_000, 63_000)
	broker.fill(odnoB, ledger.SideBuy, 1, 63_000, today)
	restart("second slice 1@63,000 (order fee 25.2)")

	odnoC := dispatch("l12-sell-c", ledger.SideSell, 9, 61_350)
	v.fillOrder(odnoC, 9, 552_150, 61_350)
	broker.fill(odnoC, ledger.SideSell, 9, 552_150, today)
	restart("sell 9@61,350 (fee 110.43, sub-won tax)")

	led, _, err := loadLiveSnapshot(f.ledger)
	if err != nil {
		t.Fatal(err)
	}
	if !livePosQty(led, "005930").IsZero() {
		t.Fatalf("expected flat position after the sell, got %d ticks", livePosQty(led, "005930").Ticks())
	}
}

func TestWP8bL12KISOrderResponsesNeverCarryAnImmediateFill(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		mode wp8bOrderMode
	}{
		{"ack", wp8bOrderAck},
		{"numeric_reject", wp8bOrderNumericReject},
		{"http_500", wp8bOrderHTTP500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			v.setOrderMode(tc.mode)
			wal, err := execution.OpenWAL(f.wal)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = wal.Close() }()
			g, err := execution.NewGuardedExecutor(wp8bKISClient(t, v, f), execution.LiveSafetyFlags{Mode: execution.ModePaper}, wal)
			if err != nil {
				t.Fatal(err)
			}
			led, _, err := loadLiveSnapshot(f.ledger)
			if err != nil {
				t.Fatal(err)
			}
			qty, _ := fixed.QtyFromInt(7)
			px, _ := fixed.PriceFromInt(60_050)
			nowUs := timeline.UtcMicros(time.Now().UTC().UnixMicro())
			rep, _ := g.Dispatch(context.Background(), led, execution.OrderRequest{
				ClientOrderID: "l12-kis-" + tc.name,
				IntentID:      "intent:l12-kis-" + tc.name,
				ApprovalEpoch: g.CurrentHaltEpoch(),
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				TIF:           execution.TIFDay,
				Qty:           qty,
				ExpectedPrice: px,
				DecisionTime:  timeline.NewDecisionTime(nowUs),
				Date:          timeline.DateFromKSTMicros(nowUs),
			})
			if v.orderPostCount() != 1 {
				t.Fatalf("expected one order-cash POST, got %d", v.orderPostCount())
			}
			if !rep.FilledQty.IsZero() || rep.CumFillNotional.Ticks() != 0 || rep.Fee.Ticks() != 0 || rep.Tax.Ticks() != 0 {
				t.Fatalf("a KIS order response carried an immediate fill (qty=%d notional=%d fee=%d tax=%d); live fills must arrive through SyncWorkingOrders and the whole-won applyFillDelta path", rep.FilledQty.Ticks(), rep.CumFillNotional.Ticks(), rep.Fee.Ticks(), rep.Tax.Ticks())
			}
			if tc.mode == wp8bOrderAck && rep.State != execution.StateAcked {
				t.Fatalf("accepted KIS order must be Acked, got %s", rep.State)
			}
		})
	}
}
