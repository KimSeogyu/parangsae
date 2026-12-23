package binance

import (
	"context"
	"fmt"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestSpotFillFeeIsReportedInQuoteCurrency(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fills string
		want  string
	}{
		{"commission in base asset", `[{"price":"50000","qty":"1","commission":"0.001","commissionAsset":"BTC"}]`, "50"},
		{"each base commission at its own fill price", `[{"price":"50000","qty":"0.5","commission":"0.0005","commissionAsset":"BTC"},{"price":"52000","qty":"0.5","commission":"0.0005","commissionAsset":"BTC"}]`, "51"},
		{"commission in quote asset", `[{"price":"50000","qty":"1","commission":"37.5","commissionAsset":"USDT"}]`, "37.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, srv := newMockBinanceExchange(t)
			m.postBody = fmt.Sprintf(`{"symbol":"BTCUSDT","orderId":7,"status":"FILLED","origQty":"1","executedQty":"1","cummulativeQuoteQty":"50000","side":"BUY","fills":%s}`, tc.fills)
			c := newTestClient(t, srv, VenueSpot, execution.ModePaper)
			qty, _ := fixed.QtyFromInt(1)
			rep, err := c.SubmitOrder(context.Background(), execution.OrderRequest{
				ClientOrderID: "fee-1", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := fixed.FormatDecimal(rep.Fee.Ticks()); got != tc.want {
				t.Fatalf("want fee %s USDT, got %s", tc.want, got)
			}
		})
	}
}
