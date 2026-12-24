package engine_test

import (
	"strings"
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

type listing struct {
	symbol string
	market instrument.Market
}

func (l listing) factAt(t *testing.T, kind timeline.FactKind, step int64) timeline.Fact {
	t.Helper()
	at := timeline.MakeDate(2024, time.March, 5).AddDays(int(step)).USMarketCloseMicros()
	ten := mustQtyInt(t, 10)
	f := timeline.Fact{TS: bookTS(at), Symbol: l.symbol, Kind: kind}
	switch kind {
	case timeline.FactBar:
		f.Payload = pit.MarketBar{
			Date: timeline.MakeDate(2024, time.March, 5).AddDays(int(step)), Symbol: l.symbol, Market: l.market,
			RawOpen: mustPx(t, 100), RawHigh: mustPx(t, 100), RawLow: mustPx(t, 100), RawClose: mustPx(t, 100), PrevClose: mustPx(t, 100),
			Volume: mustQtyInt(t, 1_000_000), VerifiedRaw: true,
		}
	case timeline.FactQuoteL1:
		f.Payload = pit.QuoteL1{Symbol: l.symbol, Market: l.market, TimestampUs: at, BidPrice: mustPx(t, 99), BidQty: ten, AskPrice: mustPx(t, 100), AskQty: ten}
	case timeline.FactOrderBookL2:
		f.Payload = pit.OrderBookL2{
			Symbol: l.symbol, Market: l.market, TimestampUs: at, IsSnapshot: true, Sequence: uint64(step + 1),
			Bids: []pit.BookLevel{{Price: mustPx(t, 99), Qty: ten}}, Asks: []pit.BookLevel{{Price: mustPx(t, 100), Qty: ten}},
		}
	}
	return f
}

func runBuyingOn(t *testing.T, costs instrument.Market, facts []timeline.Fact, order execution.OrderRequest, orderStep int) (*engine.RunResult, error) {
	t.Helper()
	for i := range facts {
		facts[i].Seq = uint64(i + 1)
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	order.ClientOrderID, order.Side, order.Type, order.Qty = "buy", ledger.SideBuy, execution.OrderMarket, mustQtyInt(t, 1)
	cfg := usBookCfg(t, 1)
	cfg.Costs.Market = costs
	return engine.Run(stream, &bookStepStrat{name: "buy_once", fn: func(_ *engine.CausalContext, step int) ([]execution.OrderRequest, error) {
		if step == orderStep {
			return []execution.OrderRequest{order}, nil
		}
		return nil, nil
	}}, cfg)
}

func requireRunError(t *testing.T, res *engine.RunResult, err error, wants ...string) {
	t.Helper()
	if err == nil || res != nil {
		t.Fatalf("result=%+v err=%v, want no result and an error naming %q", res, err, wants)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not name %q", err, want)
		}
	}
}

func factKindName(kind timeline.FactKind) string {
	return map[timeline.FactKind]string{timeline.FactBar: "bars", timeline.FactQuoteL1: "quotes", timeline.FactOrderBookL2: "books"}[kind]
}

func TestOrderForAPerpetualFailsTheRun(t *testing.T) {
	perp := listing{"BTCUSDT", instrument.MarketCryptoPerp}
	unrelated := listing{"ETHUSDT", instrument.MarketCryptoSpot}
	for _, kind := range []timeline.FactKind{timeline.FactBar, timeline.FactQuoteL1, timeline.FactOrderBookL2} {
		t.Run(factKindName(kind), func(t *testing.T) {
			for _, costs := range []instrument.Market{instrument.MarketCryptoPerp, instrument.MarketCryptoSpot, instrument.MarketUS} {
				for _, declared := range []instrument.Market{0, instrument.MarketCryptoPerp} {
					facts := []timeline.Fact{perp.factAt(t, kind, 0), perp.factAt(t, kind, 1), perp.factAt(t, kind, 2)}
					res, err := runBuyingOn(t, costs, facts, execution.OrderRequest{Symbol: perp.symbol, Market: declared}, 0)
					requireRunError(t, res, err, "perpetual", "not supported", perp.symbol)
				}
			}
			facts := []timeline.Fact{unrelated.factAt(t, timeline.FactBar, 0), perp.factAt(t, kind, 1), perp.factAt(t, kind, 2)}
			res, err := runBuyingOn(t, instrument.MarketCryptoSpot, facts, execution.OrderRequest{Symbol: perp.symbol}, 0)
			requireRunError(t, res, err, "perpetual", "not supported", perp.symbol)
		})
	}
}

func TestSnapshotWithoutAMarketKeepsTheMarketOfTheQuotes(t *testing.T) {
	perp, unnamed := listing{"BTCUSDT", instrument.MarketCryptoPerp}, listing{"BTCUSDT", 0}
	facts := []timeline.Fact{perp.factAt(t, timeline.FactQuoteL1, 0), unnamed.factAt(t, timeline.FactOrderBookL2, 1), unnamed.factAt(t, timeline.FactOrderBookL2, 2)}
	res, err := runBuyingOn(t, instrument.MarketCryptoSpot, facts, execution.OrderRequest{Symbol: perp.symbol}, 1)
	requireRunError(t, res, err, "perpetual", "not supported", perp.symbol)
}

func TestOrderInAnotherCurrencyFailsTheRun(t *testing.T) {
	aapl := listing{"AAPL", instrument.MarketUS}
	samsung := listing{"005930", instrument.MarketKRXKOSPI}
	for _, kind := range []timeline.FactKind{timeline.FactBar, timeline.FactQuoteL1, timeline.FactOrderBookL2} {
		t.Run(factKindName(kind), func(t *testing.T) {
			for _, declared := range []instrument.Market{0, instrument.MarketUS} {
				facts := []timeline.Fact{aapl.factAt(t, kind, 0), aapl.factAt(t, kind, 1), aapl.factAt(t, kind, 2)}
				res, err := runBuyingOn(t, instrument.MarketKRXKOSPI, facts, execution.OrderRequest{Symbol: aapl.symbol, Market: declared}, 0)
				requireRunError(t, res, err, "currency", "USD", "KRW", aapl.symbol)
			}
			facts := []timeline.Fact{samsung.factAt(t, timeline.FactBar, 0), aapl.factAt(t, kind, 1), aapl.factAt(t, kind, 2)}
			res, err := runBuyingOn(t, instrument.MarketKRXKOSPI, facts, execution.OrderRequest{Symbol: aapl.symbol}, 0)
			requireRunError(t, res, err, "currency", "USD", "KRW", aapl.symbol)
		})
	}
}

func TestDeclaredQuoteCurrencyMustBeTheAccountCurrency(t *testing.T) {
	spot := listing{"BTCUSDT", instrument.MarketCryptoSpot}
	for quote, wantFill := range map[ledger.Currency]bool{"": true, ledger.CurrencyUSDT: true, ledger.CurrencyUSD: false} {
		facts := []timeline.Fact{spot.factAt(t, timeline.FactBar, 0), spot.factAt(t, timeline.FactBar, 1)}
		res, err := runBuyingOn(t, instrument.MarketCryptoSpot, facts, execution.OrderRequest{Symbol: spot.symbol, QuoteCurrency: quote}, 0)
		if !wantFill {
			requireRunError(t, res, err, "currency", "USDT")
			continue
		}
		if err != nil || len(res.Fills) != 1 {
			t.Fatalf("quote currency %q: result=%+v err=%v, want one fill", quote, res, err)
		}
	}
}

func TestFactsOfOtherMarketsStayUsableAsSignals(t *testing.T) {
	for name, tc := range map[string]struct {
		signal, traded listing
	}{
		"US prices for a KRW account":         {listing{"AAPL", instrument.MarketUS}, listing{"005930", instrument.MarketKRXKOSPI}},
		"perpetual prices for a spot account": {listing{"BTCUSDT.PERP", instrument.MarketCryptoPerp}, listing{"BTCUSDT", instrument.MarketCryptoSpot}},
	} {
		t.Run(name, func(t *testing.T) {
			var facts []timeline.Fact
			for step := range int64(3) {
				facts = append(facts,
					tc.signal.factAt(t, timeline.FactBar, step), tc.signal.factAt(t, timeline.FactQuoteL1, step),
					tc.traded.factAt(t, timeline.FactBar, step))
			}
			res, err := runBuyingOn(t, tc.traded.market, facts, execution.OrderRequest{Symbol: tc.traded.symbol}, 0)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Fills) != 1 || res.Fills[0].Symbol != tc.traded.symbol || res.Marks[tc.signal.symbol].Ticks() < 99*fixed.Scale {
				t.Fatalf("fills=%+v marks=%+v, want one fill of %s and a mark of %s", res.Fills, res.Marks, tc.traded.symbol, tc.signal.symbol)
			}
		})
	}
}
