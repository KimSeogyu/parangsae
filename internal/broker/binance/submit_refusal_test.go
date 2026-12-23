package binance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestPerpStopOrdersAreRefusedBeforeSending(t *testing.T) {
	qty, _ := fixed.QtyFromInt(1)
	stopPx, _ := fixed.PriceFromInt(40_000)
	limitPx, _ := fixed.PriceFromInt(39_900)
	for _, tc := range []struct {
		name  string
		typ   execution.OrderType
		limit fixed.Price
	}{
		{"stop market", execution.OrderStop, fixed.Price{}},
		{"stop limit", execution.OrderStopLimit, limitPx},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, srv := newMockBinanceExchange(t)
			m.postStatus = http.StatusBadRequest
			m.postBody = `{"code":-4120,"msg":"Order type not supported for this endpoint. Please use the Algo Order API endpoints instead."}`
			g, wal := newTestGuard(t, newTestClient(t, srv, VenuePerp, execution.ModePaper), nil, execution.ModePaper)
			_, err := g.Dispatch(context.Background(), nil, execution.OrderRequest{
				ClientOrderID: "protect-1", Symbol: "BTCUSDT", Market: instrument.MarketCryptoPerp, Side: ledger.SideSell, Type: tc.typ, Qty: qty, StopPrice: stopPx, LimitPrice: tc.limit,
			})
			if !errors.Is(err, execution.ErrInvalidOrder) {
				t.Fatalf("want ErrInvalidOrder, got %v", err)
			}
			if g.IsHalted() || wal.Has("protect-1") || len(m.requests) != 0 {
				t.Fatalf("refused stop must not halt, log or send: halted=%v logged=%v requests=%v", g.IsHalted(), wal.Has("protect-1"), m.requests)
			}
		})
	}
}

func TestVenueRefusalCodesRejectTheOrderWithoutHalting(t *testing.T) {
	qty, _ := fixed.QtyFromInt(1)
	px, _ := fixed.PriceFromInt(50_000)
	for _, code := range []int{-4120, -1021, -1022} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			m, srv := newMockBinanceExchange(t)
			m.postStatus = http.StatusBadRequest
			m.postBody = fmt.Sprintf(`{"code":%d,"msg":"refused"}`, code)
			g, _ := newTestGuard(t, newTestClient(t, srv, VenuePerp, execution.ModePaper), nil, execution.ModePaper)
			rep, err := g.Dispatch(context.Background(), nil, execution.OrderRequest{
				ClientOrderID: "refused-1", Symbol: "BTCUSDT", Market: instrument.MarketCryptoPerp, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty, ExpectedPrice: px,
			})
			if !errors.Is(err, execution.ErrOrderRejected) || rep.State != execution.StateRejected || g.IsHalted() {
				t.Fatalf("want Rejected without halt: state=%s halted=%v err=%v", rep.State, g.IsHalted(), err)
			}
		})
	}
}
