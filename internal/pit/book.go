package pit

import (
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	ErrInvalidTradeTick   = errors.New("pit: invalid trade tick")
	ErrInvalidQuoteL1     = errors.New("pit: invalid level-1 quote")
	ErrInvalidOrderBookL2 = errors.New("pit: invalid level-2 order book")
)

type AggressorSide uint8

const (
	AggressorUnknown AggressorSide = 0
	AggressorBuy     AggressorSide = 1
	AggressorSell    AggressorSide = 2
)

func (s AggressorSide) String() string {
	switch s {
	case AggressorBuy:
		return "BUY"
	case AggressorSell:
		return "SELL"
	default:
		return ""
	}
}

func ParseAggressorSide(raw string) (AggressorSide, error) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "", "UNKNOWN":
		return AggressorUnknown, nil
	case "BUY", "B":
		return AggressorBuy, nil
	case "SELL", "S":
		return AggressorSell, nil
	default:
		return AggressorUnknown, fmt.Errorf("%w: unknown aggressor side %q", ErrInvalidTradeTick, raw)
	}
}

type TradeTick struct {
	Symbol        string
	Market        instrument.Market
	Price         fixed.Price
	Qty           fixed.Qty
	AggressorSide AggressorSide
	TradeID       string
	TimestampUs   timeline.UtcMicros
}

func (t *TradeTick) Clone() any {
	if t == nil {
		return (*TradeTick)(nil)
	}
	cp := *t
	return &cp
}

type QuoteL1 struct {
	Symbol      string
	Market      instrument.Market
	BidPrice    fixed.Price
	BidQty      fixed.Qty
	AskPrice    fixed.Price
	AskQty      fixed.Qty
	TimestampUs timeline.UtcMicros
}

func (q *QuoteL1) Clone() any {
	if q == nil {
		return (*QuoteL1)(nil)
	}
	cp := *q
	return &cp
}

type BookLevel struct {
	Price fixed.Price
	Qty   fixed.Qty
}

type OrderBookL2 struct {
	Symbol      string
	Market      instrument.Market
	IsSnapshot  bool
	Sequence    uint64
	Bids        []BookLevel
	Asks        []BookLevel
	TimestampUs timeline.UtcMicros
}

func cloneBookLevels(levels []BookLevel) []BookLevel {
	if levels == nil {
		return nil
	}
	cp := make([]BookLevel, len(levels))
	copy(cp, levels)
	return cp
}

func (b OrderBookL2) Clone() any {
	cp := b
	cp.Bids = cloneBookLevels(b.Bids)
	cp.Asks = cloneBookLevels(b.Asks)
	return cp
}

func (b *OrderBookL2) ClonePtr() any {
	if b == nil {
		return (*OrderBookL2)(nil)
	}
	cp := b.Clone().(OrderBookL2)
	return &cp
}

func isValidBookMarket(m instrument.Market) bool {
	return m == 0 ||
		m == instrument.MarketKRXKOSPI ||
		m == instrument.MarketKRXKOSDAQ ||
		m == instrument.MarketKRXETF ||
		m == instrument.MarketUS ||
		m == instrument.MarketCryptoSpot ||
		m == instrument.MarketCryptoPerp
}

func validateBookHeader(symbol string, market instrument.Market, ts timeline.UtcMicros, sentinel error) error {
	if symbol == "" || strings.TrimSpace(symbol) != symbol {
		return fmt.Errorf("%w: invalid symbol %q", sentinel, symbol)
	}
	if !isValidBookMarket(market) {
		return fmt.Errorf("%w: invalid market %d", sentinel, market)
	}
	if ts < 0 {
		return fmt.Errorf("%w: negative timestamp %d", sentinel, ts)
	}
	return nil
}

func ValidateTradeTick(t TradeTick) error {
	if err := validateBookHeader(t.Symbol, t.Market, t.TimestampUs, ErrInvalidTradeTick); err != nil {
		return err
	}
	if t.Price.Ticks() <= 0 {
		return fmt.Errorf("%w: price must be positive", ErrInvalidTradeTick)
	}
	if t.Qty.Ticks() <= 0 {
		return fmt.Errorf("%w: qty must be positive", ErrInvalidTradeTick)
	}
	if t.AggressorSide > AggressorSell {
		return fmt.Errorf("%w: invalid aggressor side %d", ErrInvalidTradeTick, t.AggressorSide)
	}
	return nil
}

func validateQuoteSide(px fixed.Price, qty fixed.Qty, side string) (bool, error) {
	present := px.Ticks() > 0 || qty.Ticks() > 0
	if !present {
		return false, nil
	}
	if px.Ticks() <= 0 || qty.Ticks() <= 0 {
		return false, fmt.Errorf("%w: invalid %s side", ErrInvalidQuoteL1, side)
	}
	return true, nil
}

func ValidateQuoteL1(q QuoteL1) error {
	if err := validateBookHeader(q.Symbol, q.Market, q.TimestampUs, ErrInvalidQuoteL1); err != nil {
		return err
	}
	hasBid, err := validateQuoteSide(q.BidPrice, q.BidQty, "bid")
	if err != nil {
		return err
	}
	hasAsk, err := validateQuoteSide(q.AskPrice, q.AskQty, "ask")
	if err != nil {
		return err
	}
	if !hasBid && !hasAsk {
		return fmt.Errorf("%w: at least one side required", ErrInvalidQuoteL1)
	}
	if hasBid && hasAsk && q.BidPrice.Ticks() > q.AskPrice.Ticks() {
		return fmt.Errorf("%w: crossed quote bid=%d > ask=%d", ErrInvalidQuoteL1, q.BidPrice.Ticks(), q.AskPrice.Ticks())
	}
	return nil
}

func validateBookSideLevels(levels []BookLevel, isSnapshot bool) error {
	for _, lv := range levels {
		if lv.Price.Ticks() <= 0 {
			return fmt.Errorf("%w: level price must be positive", ErrInvalidOrderBookL2)
		}
		if isSnapshot && lv.Qty.Ticks() <= 0 {
			return fmt.Errorf("%w: snapshot level qty must be positive", ErrInvalidOrderBookL2)
		}
	}
	return nil
}

func checkSnapshotSpread(bids, asks []BookLevel) error {
	if len(bids) == 0 || len(asks) == 0 {
		return nil
	}
	maxBid := bids[0].Price.Ticks()
	for _, lv := range bids[1:] {
		maxBid = max(maxBid, lv.Price.Ticks())
	}
	minAsk := asks[0].Price.Ticks()
	for _, lv := range asks[1:] {
		minAsk = min(minAsk, lv.Price.Ticks())
	}
	if maxBid > minAsk {
		return fmt.Errorf("%w: crossed snapshot max_bid=%d > min_ask=%d", ErrInvalidOrderBookL2, maxBid, minAsk)
	}
	return nil
}

func ValidateOrderBookL2(b OrderBookL2) error {
	if err := validateBookHeader(b.Symbol, b.Market, b.TimestampUs, ErrInvalidOrderBookL2); err != nil {
		return err
	}
	if err := validateBookSideLevels(b.Bids, b.IsSnapshot); err != nil {
		return err
	}
	if err := validateBookSideLevels(b.Asks, b.IsSnapshot); err != nil {
		return err
	}
	if b.IsSnapshot {
		return checkSnapshotSpread(b.Bids, b.Asks)
	}
	return nil
}
