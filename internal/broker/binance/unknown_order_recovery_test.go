package binance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestUnknownOrderIsNotResolvedFromAnotherClientsMatchingOrder(t *testing.T) {
	for _, venue := range []struct {
		name   string
		venue  Venue
		market instrument.Market
	}{
		{"spot", VenueSpot, instrument.MarketCryptoSpot},
		{"perp", VenuePerp, instrument.MarketCryptoPerp},
	} {
		t.Run(venue.name, func(t *testing.T) {
			m, srv := newMockBinanceExchange(t)
			m.postStatus = http.StatusGatewayTimeout
			m.postBody = `{"code":-1007,"msg":"Timeout waiting for response from backend server."}`
			m.queryStatus = http.StatusBadRequest
			m.queryBody = `{"code":-2013,"msg":"Order does not exist."}`
			m.allOrders = fmt.Sprintf(`[{"symbol":"BTCUSDT","orderId":55,"clientOrderId":"manual-9","origQty":"1","executedQty":"1","cummulativeQuoteQty":"49000","cumQuote":"49000","status":"FILLED","side":"BUY","updateTime":%d}]`, time.Now().UnixMilli())
			g, _ := newTestGuard(t, newTestClient(t, srv, venue.venue, execution.ModePaper), nil, execution.ModePaper)

			qty, _ := fixed.QtyFromInt(1)
			px, _ := fixed.PriceFromInt(50_000)
			_, err := g.Dispatch(context.Background(), nil, execution.OrderRequest{
				ClientOrderID: "mine-1", Symbol: "BTCUSDT", Market: venue.market, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qty, ExpectedPrice: px,
			})
			if !errors.Is(err, ErrOrderTimeout) {
				t.Fatalf("want ErrOrderTimeout, got %v", err)
			}
			rep, err := g.ResolveUnknown(context.Background(), "mine-1", timeline.Date{}, true)
			if err != nil || rep.State != execution.StateUnknown {
				t.Fatalf("order must stay Unknown: state=%s err=%v", rep.State, err)
			}
			entry, ok := g.Order("mine-1")
			if !ok || entry.BrokerOrderID != "" || !entry.FilledQty.IsZero() {
				t.Fatalf("foreign order was adopted: %+v", entry)
			}
		})
	}
}
