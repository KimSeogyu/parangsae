package engine

import (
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
	if bar.Market == instrument.MarketUS {
		return bar.Date.USMarketOpenMicros()
	}
	return bar.Date.KSTMarketOpenMicros()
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
