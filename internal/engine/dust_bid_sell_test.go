package engine_test

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	halfUnit       = fixed.Scale / 2
	fortyNineCents = 49 * fixed.Scale / 100
)

func tickLevel(t *testing.T, priceTicks, qtyTicks int64) pit.BookLevel {
	t.Helper()
	px, err := fixed.NewPrice(priceTicks)
	if err != nil {
		t.Fatal(err)
	}
	qty, err := fixed.NewQty(qtyTicks)
	if err != nil {
		t.Fatal(err)
	}
	return pit.BookLevel{Price: px, Qty: qty}
}

func sellHoldingsIntoBids(t *testing.T, bids []pit.BookLevel, sellTicks int64, tif execution.TimeInForce) (*engine.RunResult, bool) {
	t.Helper()
	const sym = "DOGEUSDT"
	start := timeline.MakeDate(2024, time.January, 2).USMarketOpenMicros()
	asks := []pit.BookLevel{tickLevel(t, 51*fixed.Scale/100, 100*fixed.Scale)}
	var facts []timeline.Fact
	for i := range 5 {
		ts := start + timeline.UtcMicros(i)*1_000_000
		facts = append(facts, timeline.Fact{
			TS: bookTS(ts), Seq: uint64(i + 1), Symbol: sym, Kind: timeline.FactOrderBookL2,
			Payload: pit.OrderBookL2{
				Symbol: sym, Market: instrument.MarketCryptoSpot, IsSnapshot: true, Sequence: uint64(i + 1), TimestampUs: ts,
				Bids: bids, Asks: asks,
			},
		})
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	sellQty, err := fixed.NewQty(sellTicks)
	if err != nil {
		t.Fatal(err)
	}
	pendingAtEnd := false
	strat := &bookStepStrat{name: "sell_into_bids", fn: func(ctx *engine.CausalContext, step int) ([]execution.OrderRequest, error) {
		pendingAtEnd = ctx.HasPendingOrder(sym)
		switch step {
		case 0:
			return []execution.OrderRequest{{ClientOrderID: "buy", Symbol: sym, Market: instrument.MarketCryptoSpot, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: mustQtyInt(t, 10)}}, nil
		case 1:
			return []execution.OrderRequest{{ClientOrderID: "sell", Symbol: sym, Market: instrument.MarketCryptoSpot, Side: ledger.SideSell, Type: execution.OrderMarket, TIF: tif, Qty: sellQty}}, nil
		}
		return nil, nil
	}}
	cfg := usBookCfg(t, 1)
	cfg.Costs.Market = instrument.MarketCryptoSpot
	res, err := engine.Run(stream, strat, cfg)
	if err != nil {
		t.Fatalf("a dust-sized fill must not abort the run: %v", err)
	}
	if res.ConservationErr != nil {
		t.Fatal(res.ConservationErr)
	}
	return res, pendingAtEnd
}

func requireOneSellFill(t *testing.T, res *engine.RunResult, priceTicks, qtyTicks int64) {
	t.Helper()
	if len(res.Fills) != 2 {
		t.Fatalf("want the buy and one sell fill, got %+v", res.Fills)
	}
	sell := res.Fills[1]
	if sell.Side != ledger.SideSell || sell.Price.Ticks() != priceTicks || sell.Qty.Ticks() != qtyTicks {
		t.Fatalf("sell fill = %+v, want %d ticks at %d", sell, qtyTicks, priceTicks)
	}
}

func TestSellSkipsBidLevelsWorthLessThanOneTick(t *testing.T) {
	bids := []pit.BookLevel{tickLevel(t, halfUnit, 1), tickLevel(t, fortyNineCents, 10*fixed.Scale)}
	for _, tif := range []execution.TimeInForce{execution.TIFDay, execution.TIFGTC, execution.TIFIOC, execution.TIFFOK} {
		res, pending := sellHoldingsIntoBids(t, bids, 5*fixed.Scale, tif)
		requireOneSellFill(t, res, fortyNineCents, 5*fixed.Scale)
		if len(res.RejectedOrders) != 0 || pending {
			t.Fatalf("tif %v: rejects=%+v pending=%t, want a complete fill", tif, res.RejectedOrders, pending)
		}
	}
}

func TestSellRemainderWorthLessThanOneTickIsRejected(t *testing.T) {
	bids := []pit.BookLevel{tickLevel(t, halfUnit, 5*fixed.Scale), tickLevel(t, fortyNineCents, 10*fixed.Scale)}
	for _, tif := range []execution.TimeInForce{execution.TIFDay, execution.TIFGTC, execution.TIFIOC} {
		res, pending := sellHoldingsIntoBids(t, bids, 5*fixed.Scale+1, tif)
		requireOneSellFill(t, res, halfUnit, 5*fixed.Scale)
		if len(res.RejectedOrders) != 1 || res.RejectedOrders[0].Reason != ledger.ErrZeroNotional.Error() || pending {
			t.Fatalf("tif %v: rejects=%+v pending=%t, want the dust remainder rejected", tif, res.RejectedOrders, pending)
		}
	}
}

func TestFOKSellEndingInDustIsRejectedWithoutFills(t *testing.T) {
	bids := []pit.BookLevel{tickLevel(t, halfUnit, 5*fixed.Scale), tickLevel(t, fortyNineCents, 10*fixed.Scale)}
	res, pending := sellHoldingsIntoBids(t, bids, 5*fixed.Scale+1, execution.TIFFOK)
	if len(res.Fills) != 1 || len(res.RejectedOrders) != 1 || res.RejectedOrders[0].Reason != ledger.ErrZeroNotional.Error() || pending {
		t.Fatalf("fills=%+v rejects=%+v pending=%t, want no sell fill and one dust reject", res.Fills, res.RejectedOrders, pending)
	}
}
