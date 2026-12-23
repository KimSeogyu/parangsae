package engine

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func BarOpenMicros(bar pit.MarketBar) timeline.UtcMicros {
	if bar.BarStartUs > 0 {
		return bar.BarStartUs
	}
	switch bar.Market {
	case instrument.MarketUS:
		return bar.Date.USMarketOpenMicros()
	case instrument.MarketCryptoSpot, instrument.MarketCryptoPerp:
		return timeline.UtcMicros(bar.Date.TimeUTC().UnixMicro())
	default:
		return bar.Date.KSTMarketOpenMicros()
	}
}

func disclosurePayloadDate(p pit.DisclosureRecord, avail timeline.UtcMicros) timeline.Date {
	switch pd := p.Payload.(type) {
	case event.ParsedDisclosure:
		if !pd.EventDate.IsZero() {
			return pd.EventDate
		}
	case *event.ParsedDisclosure:
		if pd != nil && !pd.EventDate.IsZero() {
			return pd.EventDate
		}
	}
	if p.EventTs.Micros() > 0 {
		return timeline.DateFromKSTMicros(p.EventTs.Micros())
	}
	return timeline.DateFromKSTMicros(avail)
}

func parsedDisclosureDate(p event.ParsedDisclosure, avail timeline.UtcMicros) timeline.Date {
	if !p.EventDate.IsZero() {
		return p.EventDate
	}
	return timeline.DateFromKSTMicros(avail)
}

func availableDateFlag(isNil bool, avail timeline.UtcMicros) (timeline.Date, bool, bool) {
	if isNil {
		return timeline.Date{}, false, false
	}
	return timeline.DateFromKSTMicros(avail), true, false
}

func barDateAndMarket(p pit.MarketBar) (timeline.Date, bool, bool) {
	return p.Date, !p.Date.IsZero(), p.Market == instrument.MarketUS
}

func corpActionDateAndMarket(p ledger.CorpAction) (timeline.Date, bool, bool) {
	return p.Date, !p.Date.IsZero(), p.Market == instrument.MarketUS
}

func disclosureOrRecordDate(f timeline.Fact) (timeline.Date, bool, bool) {
	avail := f.TS.Available.Micros()
	switch p := f.Payload.(type) {
	case pit.DisclosureRecord:
		return disclosurePayloadDate(p, avail), true, false
	case *pit.DisclosureRecord:
		if p != nil {
			return disclosurePayloadDate(*p, avail), true, false
		}
	case event.ParsedDisclosure:
		return parsedDisclosureDate(p, avail), true, false
	case *event.ParsedDisclosure:
		if p != nil {
			return parsedDisclosureDate(*p, avail), true, false
		}
	case pit.FundamentalRecord:
		return availableDateFlag(false, avail)
	case *pit.FundamentalRecord:
		return availableDateFlag(p == nil, avail)
	case pit.SeriesRecord:
		return availableDateFlag(false, avail)
	case *pit.SeriesRecord:
		return availableDateFlag(p == nil, avail)
	}
	return timeline.Date{}, false, false
}

type bookDateResult struct {
	date    timeline.Date
	ok      bool
	isUS    bool
	matched bool
}

func dateForMarketTimestamp(us timeline.UtcMicros, m instrument.Market) timeline.Date {
	switch m {
	case instrument.MarketUS:
		return timeline.DateFromNYMicros(us)
	case instrument.MarketCryptoSpot, instrument.MarketCryptoPerp:
		return timeline.DateFromUTCMicros(us)
	default:
		return timeline.DateFromKSTMicros(us)
	}
}

func bookDateAndMarket(tsUs, avail timeline.UtcMicros, m instrument.Market) bookDateResult {
	isUS := m == instrument.MarketUS
	useUs := tsUs
	if useUs <= 0 {
		useUs = avail
	}
	if useUs <= 0 {
		return bookDateResult{isUS: isUS, matched: true}
	}
	return bookDateResult{date: dateForMarketTimestamp(useUs, m), ok: true, isUS: isUS, matched: true}
}

func bookPayloadDateAndMarket(f timeline.Fact) bookDateResult {
	avail := f.TS.Available.Micros()
	switch p := f.Payload.(type) {
	case pit.TradeTick:
		return bookDateAndMarket(p.TimestampUs, avail, p.Market)
	case *pit.TradeTick:
		if p == nil {
			return bookDateResult{matched: true}
		}
		return bookDateAndMarket(p.TimestampUs, avail, p.Market)
	case pit.QuoteL1:
		return bookDateAndMarket(p.TimestampUs, avail, p.Market)
	case *pit.QuoteL1:
		if p == nil {
			return bookDateResult{matched: true}
		}
		return bookDateAndMarket(p.TimestampUs, avail, p.Market)
	case pit.OrderBookL2:
		return bookDateAndMarket(p.TimestampUs, avail, p.Market)
	case *pit.OrderBookL2:
		if p == nil {
			return bookDateResult{matched: true}
		}
		return bookDateAndMarket(p.TimestampUs, avail, p.Market)
	default:
		return bookDateResult{}
	}
}

func FactPayloadDateAndMarket(f timeline.Fact) (timeline.Date, bool, bool) {
	switch p := f.Payload.(type) {
	case pit.MarketBar:
		return barDateAndMarket(p)
	case *pit.MarketBar:
		if p != nil {
			return barDateAndMarket(*p)
		}
		return timeline.Date{}, false, false
	case ledger.CorpAction:
		return corpActionDateAndMarket(p)
	case *ledger.CorpAction:
		if p != nil {
			return corpActionDateAndMarket(*p)
		}
		return timeline.Date{}, false, false
	default:
		if r := bookPayloadDateAndMarket(f); r.matched {
			return r.date, r.ok, r.isUS
		}
		return disclosureOrRecordDate(f)
	}
}

func isKRXMarket(m instrument.Market) bool {
	return instrument.IsKRXExchangeMarket(m)
}

func hasValidBarOHLC(bar pit.MarketBar) bool {
	o, h, l, c := bar.RawOpen.Ticks(), bar.RawHigh.Ticks(), bar.RawLow.Ticks(), bar.RawClose.Ticks()
	if o <= 0 || h <= 0 || l <= 0 || c <= 0 {
		return false
	}
	return l <= o && l <= c && o <= h && c <= h
}

func isValidVerifiedCloseMark(bar pit.MarketBar) bool {
	if !bar.VerifiedRaw || bar.IsDelisted || bar.IsHalted || bar.IsVITriggered || bar.Volume.IsZero() {
		return false
	}
	if !hasValidBarOHLC(bar) {
		return false
	}
	if isKRXMarket(bar.Market) && !instrument.IsOnKRXTickGrid(bar.RawClose, bar.Market, bar.Date) {
		return false
	}
	return true
}

func minPrice(a, b fixed.Price) fixed.Price {
	if a.Ticks() <= b.Ticks() {
		return a
	}
	return b
}

func maxPrice(a, b fixed.Price) fixed.Price {
	if a.Ticks() >= b.Ticks() {
		return a
	}
	return b
}

func updateExplicitDateFromBook(f timeline.Fact, explicitDate *timeline.Date) {
	if d, ok, _ := FactPayloadDateAndMarket(f); ok && d.After(*explicitDate) {
		*explicitDate = d
	}
}

func (rs *runState) ingestBookFact(f timeline.Fact, explicitDate *timeline.Date) error {
	switch f.Kind {
	case timeline.FactTradeTick:
		return rs.ingestTradeTickFact(f, explicitDate)
	case timeline.FactQuoteL1:
		return rs.ingestQuoteL1Fact(f, explicitDate)
	case timeline.FactOrderBookL2:
		return rs.ingestOrderBookL2Fact(f, explicitDate)
	}
	return nil
}

func (rs *runState) ingestTradeTickFact(f timeline.Fact, explicitDate *timeline.Date) error {
	var tick pit.TradeTick
	switch p := f.Payload.(type) {
	case pit.TradeTick:
		tick = p
	case *pit.TradeTick:
		if p == nil {
			return fmt.Errorf("%w: FactTradeTick nil payload", ErrInvalidFactPayload)
		}
		tick = *p
	default:
		return fmt.Errorf("%w: FactTradeTick got %T", ErrInvalidFactPayload, f.Payload)
	}
	if err := rs.books.applyTradeTick(f, tick); err != nil {
		return err
	}
	updateExplicitDateFromBook(f, explicitDate)
	return nil
}

func (rs *runState) ingestQuoteL1Fact(f timeline.Fact, explicitDate *timeline.Date) error {
	var quote pit.QuoteL1
	switch p := f.Payload.(type) {
	case pit.QuoteL1:
		quote = p
	case *pit.QuoteL1:
		if p == nil {
			return fmt.Errorf("%w: FactQuoteL1 nil payload", ErrInvalidFactPayload)
		}
		quote = *p
	default:
		return fmt.Errorf("%w: FactQuoteL1 got %T", ErrInvalidFactPayload, f.Payload)
	}
	if err := rs.books.applyQuoteL1(f, quote); err != nil {
		return err
	}
	updateExplicitDateFromBook(f, explicitDate)
	return nil
}

func (rs *runState) ingestOrderBookL2Fact(f timeline.Fact, explicitDate *timeline.Date) error {
	var ob pit.OrderBookL2
	switch p := f.Payload.(type) {
	case pit.OrderBookL2:
		ob = p
	case *pit.OrderBookL2:
		if p == nil {
			return fmt.Errorf("%w: FactOrderBookL2 nil payload", ErrInvalidFactPayload)
		}
		ob = *p
	default:
		return fmt.Errorf("%w: FactOrderBookL2 got %T", ErrInvalidFactPayload, f.Payload)
	}
	if err := rs.books.applyOrderBookL2(f, ob); err != nil {
		return err
	}
	updateExplicitDateFromBook(f, explicitDate)
	return nil
}
