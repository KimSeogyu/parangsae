package binance

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestSpotHoldingCanBeSoldReduceOnlyAfterDailyLossHalt(t *testing.T) {
	m, srv := newMockBinanceExchange(t)
	m.postBody = `{"symbol":"BTCUSDT","orderId":31,"clientOrderId":"exit-1","status":"NEW","origQty":"2","executedQty":"0","side":"SELL"}`
	g, _ := newTestGuard(t, newTestClient(t, srv, VenueSpot, execution.ModePaper), nil, execution.ModePaper)

	cash, _ := fixed.CashFromInt(10_000)
	local, err := ledger.NewWithCurrency(cash, ledger.CurrencyUSDT, ledger.AccountingFIFO)
	if err != nil {
		t.Fatal(err)
	}
	held, _ := fixed.QtyFromInt(2)
	local.Positions["BTCUSDT"] = &ledger.Position{Symbol: "BTCUSDT", Qty: held, CostBasisTicks: 100_000 * fixed.Scale}
	loss, _ := fixed.CashFromInt(200_000)
	today := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UnixMicro()))
	if err := g.AddDailyLoss(today, loss); err != nil && !errors.Is(err, execution.ErrHalted) {
		t.Fatal(err)
	}
	if !g.IsHalted() {
		t.Fatal("daily loss above the limit must halt the executor")
	}

	px, _ := fixed.PriceFromInt(50_000)
	exit := execution.OrderRequest{
		ClientOrderID: "exit-1", Symbol: "BTCUSDT", Market: instrument.MarketCryptoSpot, Side: ledger.SideSell, Type: execution.OrderMarket,
		Qty: held, ExpectedPrice: px, ReduceOnly: true, ApprovalEpoch: g.CurrentHaltEpoch(),
	}
	rep, err := g.Dispatch(context.Background(), local, exit)
	if err != nil || rep.State != execution.StateAcked {
		t.Fatalf("halted executor must still sell a spot holding: state=%s err=%v", rep.State, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastForm.Get("side") != "SELL" || m.lastForm.Get("quantity") != "2" || m.lastForm.Has("reduceOnly") {
		t.Fatalf("unexpected spot exit params: %v", m.lastForm)
	}
}
