package pit

import (
	"errors"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
)

func mustPrice(t *testing.T, v int64) fixed.Price {
	t.Helper()
	p, err := fixed.PriceFromInt(v)
	if err != nil {
		t.Fatalf("PriceFromInt(%d): %v", v, err)
	}
	return p
}

func mustQty(t *testing.T, v int64) fixed.Qty {
	t.Helper()
	q, err := fixed.QtyFromInt(v)
	if err != nil {
		t.Fatalf("QtyFromInt(%d): %v", v, err)
	}
	return q
}

func TestValidateTradeTick(t *testing.T) {
	ok := TradeTick{
		Symbol:        "005930",
		Market:        instrument.MarketKRXKOSPI,
		Price:         mustPrice(t, 70000),
		Qty:           mustQty(t, 10),
		AggressorSide: AggressorBuy,
		TradeID:       "t1",
		TimestampUs:   1_700_000_000_000_000,
	}
	if err := ValidateTradeTick(ok); err != nil {
		t.Fatalf("expected valid TradeTick, got %v", err)
	}
	badPrice := ok
	badPrice.Price = fixed.Price{}
	if err := ValidateTradeTick(badPrice); !errors.Is(err, ErrInvalidTradeTick) {
		t.Fatalf("expected ErrInvalidTradeTick for zero price, got %v", err)
	}
	badQty := ok
	badQty.Qty = fixed.Qty{}
	if err := ValidateTradeTick(badQty); !errors.Is(err, ErrInvalidTradeTick) {
		t.Fatalf("expected ErrInvalidTradeTick for zero qty, got %v", err)
	}
	badSide := ok
	badSide.AggressorSide = AggressorSide(9)
	if err := ValidateTradeTick(badSide); !errors.Is(err, ErrInvalidTradeTick) {
		t.Fatalf("expected ErrInvalidTradeTick for invalid aggressor, got %v", err)
	}
}

func TestValidateQuoteL1(t *testing.T) {
	ok := QuoteL1{
		Symbol:   "AAPL",
		Market:   instrument.MarketUS,
		BidPrice: mustPrice(t, 150),
		BidQty:   mustQty(t, 100),
		AskPrice: mustPrice(t, 151),
		AskQty:   mustQty(t, 200),
	}
	if err := ValidateQuoteL1(ok); err != nil {
		t.Fatalf("expected valid QuoteL1, got %v", err)
	}
	oneSide := QuoteL1{
		Symbol:   "AAPL",
		Market:   instrument.MarketUS,
		BidPrice: mustPrice(t, 150),
		BidQty:   mustQty(t, 100),
	}
	if err := ValidateQuoteL1(oneSide); err != nil {
		t.Fatalf("expected valid one-sided QuoteL1, got %v", err)
	}
	crossed := ok
	crossed.BidPrice = mustPrice(t, 152)
	if err := ValidateQuoteL1(crossed); !errors.Is(err, ErrInvalidQuoteL1) {
		t.Fatalf("expected ErrInvalidQuoteL1 for crossed quote, got %v", err)
	}
	empty := QuoteL1{Symbol: "AAPL"}
	if err := ValidateQuoteL1(empty); !errors.Is(err, ErrInvalidQuoteL1) {
		t.Fatalf("expected ErrInvalidQuoteL1 for empty quote, got %v", err)
	}
	missingQty := ok
	missingQty.AskQty = fixed.Qty{}
	if err := ValidateQuoteL1(missingQty); !errors.Is(err, ErrInvalidQuoteL1) {
		t.Fatalf("expected ErrInvalidQuoteL1 for missing ask qty, got %v", err)
	}
}

func TestValidateAndCloneOrderBookL2(t *testing.T) {
	ob := OrderBookL2{
		Symbol:     "005930",
		Market:     instrument.MarketKRXKOSPI,
		IsSnapshot: true,
		Sequence:   1,
		Bids:       []BookLevel{{Price: mustPrice(t, 70000), Qty: mustQty(t, 10)}},
		Asks:       []BookLevel{{Price: mustPrice(t, 70100), Qty: mustQty(t, 20)}},
	}
	if err := ValidateOrderBookL2(ob); err != nil {
		t.Fatalf("expected valid OrderBookL2, got %v", err)
	}
	cp := ob.Clone().(OrderBookL2)
	cp.Bids[0].Price = mustPrice(t, 1)
	cp.Asks[0].Qty = mustQty(t, 999)
	if ob.Bids[0].Price != mustPrice(t, 70000) || ob.Asks[0].Qty != mustQty(t, 20) {
		t.Fatalf("Clone aliased original OrderBookL2 slices")
	}
	ptrCp := (&ob).ClonePtr().(*OrderBookL2)
	ptrCp.Bids[0].Qty = mustQty(t, 500)
	if ob.Bids[0].Qty != mustQty(t, 10) {
		t.Fatalf("ClonePtr aliased original OrderBookL2 slices")
	}
	crossed := ob
	crossed.Bids = []BookLevel{{Price: mustPrice(t, 70200), Qty: mustQty(t, 10)}}
	if err := ValidateOrderBookL2(crossed); !errors.Is(err, ErrInvalidOrderBookL2) {
		t.Fatalf("expected ErrInvalidOrderBookL2 for crossed snapshot, got %v", err)
	}
	deltaZero := OrderBookL2{
		Symbol:     "005930",
		IsSnapshot: false,
		Sequence:   2,
		Bids:       []BookLevel{{Price: mustPrice(t, 70000), Qty: fixed.Qty{}}},
	}
	if err := ValidateOrderBookL2(deltaZero); err != nil {
		t.Fatalf("expected delta deletion with Qty=0 to be valid, got %v", err)
	}
}

func TestCryptoMarketsAcceptedByBookValidators(t *testing.T) {
	for _, mkt := range []instrument.Market{instrument.MarketCryptoSpot, instrument.MarketCryptoPerp} {
		tick := TradeTick{
			Symbol: "BTCUSDT", Market: mkt, Price: mustPrice(t, 45000), Qty: mustQty(t, 2),
			AggressorSide: AggressorBuy, TradeID: "c1", TimestampUs: 1_704_067_200_000_000,
		}
		if err := ValidateTradeTick(tick); err != nil {
			t.Fatalf("ValidateTradeTick(%v): %v", mkt, err)
		}
		quote := QuoteL1{
			Symbol: "BTCUSDT", Market: mkt, BidPrice: mustPrice(t, 44990), BidQty: mustQty(t, 1),
			AskPrice: mustPrice(t, 45010), AskQty: mustQty(t, 1), TimestampUs: 1_704_067_200_000_000,
		}
		if err := ValidateQuoteL1(quote); err != nil {
			t.Fatalf("ValidateQuoteL1(%v): %v", mkt, err)
		}
		ob := OrderBookL2{
			Symbol: "BTCUSDT", Market: mkt, IsSnapshot: true, Sequence: 1,
			Bids:        []BookLevel{{Price: mustPrice(t, 44990), Qty: mustQty(t, 1)}},
			Asks:        []BookLevel{{Price: mustPrice(t, 45010), Qty: mustQty(t, 1)}},
			TimestampUs: 1_704_067_200_000_000,
		}
		if err := ValidateOrderBookL2(ob); err != nil {
			t.Fatalf("ValidateOrderBookL2(%v): %v", mkt, err)
		}
	}
}
