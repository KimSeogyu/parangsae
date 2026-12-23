package engine

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestFOKOnBarsFillsCompletelyOrNotAtAll(t *testing.T) {
	const sym = "005930"
	const kospi = instrument.MarketKRXKOSPI
	const volumeShare = 1_000
	d0 := timeline.MakeDate(2024, time.March, 5)
	d1 := timeline.MakeDate(2024, time.March, 6)
	d2 := timeline.MakeDate(2024, time.March, 7)
	stream := mustStream(t, []timeline.Fact{
		mkTestKRXBarFact(1, d0, sym, kospi, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(2, d1, sym, kospi, 10_000, 10_000, 10_000, 10_000, 10_000),
		mkTestKRXBarFact(3, d2, sym, kospi, 10_000, 10_000, 10_000, 10_000, 10_000),
	})
	initCash, err := fixed.CashFromInt(100_000_000)
	if err != nil {
		t.Fatal(err)
	}
	cfg := RunConfig{
		Mode:                execution.ModeBacktest,
		InitialCash:         initCash,
		Costs:               instrument.DefaultKRXSchedule(kospi),
		FillDelayBars:       1,
		MaxParticipationBps: fixed.NewBps(1_000),
	}
	cases := []struct {
		name       string
		kind       execution.OrderType
		tif        execution.TimeInForce
		shares     int64
		wantShares int64
		wantReason string
	}{
		{"market within the volume cap", execution.OrderMarket, execution.TIFFOK, volumeShare, volumeShare, ""},
		{"market one share above the volume cap", execution.OrderMarket, execution.TIFFOK, volumeShare + 1, 0, "participation_cap_exceeded"},
		{"limit one share above the volume cap", execution.OrderLimit, execution.TIFFOK, volumeShare + 1, 0, "participation_cap_exceeded"},
		{"immediate-or-cancel still fills in part", execution.OrderMarket, execution.TIFIOC, volumeShare + 1, volumeShare, "partial_fill_participation_cap"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			qty, err := fixed.QtyFromInt(tc.shares)
			if err != nil {
				t.Fatal(err)
			}
			order := execution.OrderRequest{ClientOrderID: "o", Symbol: sym, Market: kospi, Side: ledger.SideBuy, Type: tc.kind, TIF: tc.tif, Qty: qty}
			if tc.kind == execution.OrderLimit {
				order.LimitPrice = mustPrice(11_000)
			}
			res, err := Run(stream, &funcStrat{fn: func(ctx *CausalContext) ([]execution.OrderRequest, error) {
				if ctx.Date() == d0 {
					return []execution.OrderRequest{order}, nil
				}
				return nil, nil
			}}, cfg)
			if err != nil || res.ConservationErr != nil {
				t.Fatalf("run err=%v conservation=%v", err, res.ConservationErr)
			}
			var filled int64
			for _, f := range res.Fills {
				filled += f.Qty.Ticks()
			}
			if filled != tc.wantShares*fixed.Scale {
				t.Fatalf("filled %d ticks, want %d shares", filled, tc.wantShares)
			}
			var reason string
			for _, r := range res.RejectedOrders {
				reason += r.Reason
			}
			if reason != tc.wantReason {
				t.Fatalf("reject reason %q, want %q", reason, tc.wantReason)
			}
		})
	}
}
