package main

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func isMalformedTenderOffer(doc tender.OfferDoc) bool {
	return !doc.IsShareSwap && doc.OfferPrice.IsZero() && doc.TargetShares.IsZero() &&
		doc.StartDate.IsZero() && doc.Condition == tender.ConditionUnknown
}

func isMalformedTenderResult(doc tender.ResultDoc) bool {
	return !doc.WasCancelled && doc.OfferPrice.IsZero() && doc.TargetShares.IsZero() &&
		doc.TenderedShares.IsZero() && doc.BoughtShares.IsZero()
}

func rejectMalformedTender(detail any) error {
	switch doc := detail.(type) {
	case tender.OfferDoc:
		if isMalformedTenderOffer(doc) {
			return fmt.Errorf("malformed tender offer disclosure %s", doc.RceptNo)
		}
	case tender.ResultDoc:
		if isMalformedTenderResult(doc) {
			return fmt.Errorf("malformed tender result disclosure %s", doc.RceptNo)
		}
	}
	return nil
}

func validateStreamBarOHLC(b *StreamBar, symbol string, dt timeline.Date) error {
	ohlc := barOHLC{open: b.RawOpen, high: b.RawHigh, low: b.RawLow, close: b.RawClose}
	if !b.IsHalted {
		if !isBarOHLCValid(ohlc) {
			return fmt.Errorf("invalid non-halted OHLC bounds for %s on %s", symbol, dt.ISO())
		}
		return nil
	}
	allZeroOHL := b.RawOpen.IsZero() && b.RawHigh.IsZero() && b.RawLow.IsZero()
	if !allZeroOHL && !isBarOHLCValid(ohlc) {
		return fmt.Errorf("invalid halted OHLC bounds for %s on %s", symbol, dt.ISO())
	}
	return nil
}

func validateBarSymbolAndTS(rec StreamRecord, mkt instrument.Market) error {
	if instrument.IsKRXExchangeMarket(mkt) {
		if err := opendart.ValidateKRXSymbol(rec.Symbol); err != nil {
			return err
		}
	} else if err := validateStreamSymbol(rec.Symbol); err != nil {
		return err
	}
	return validateSessionTimestamps(rec, mkt)
}

func marketDateAt(us timeline.UtcMicros, mkt instrument.Market) (timeline.Date, string) {
	switch mkt {
	case instrument.MarketUS:
		return timeline.DateFromNYMicros(us), "US"
	case instrument.MarketCryptoSpot, instrument.MarketCryptoPerp:
		return timeline.DateFromUTCMicros(us), "UTC"
	default:
		return timeline.DateFromKSTMicros(us), "KST"
	}
}

func validateSessionTimestamps(rec StreamRecord, mkt instrument.Market) error {
	date, calendar := marketDateAt(rec.EventTs.Micros(), mkt)
	beforeOpen := false
	if mkt == instrument.MarketUS {
		calendar = "US session"
		beforeOpen = rec.EventTs.Micros() < rec.Date.USMarketOpenMicros()
	}
	if date != rec.Date || beforeOpen {
		return fmt.Errorf("%s timestamp (%d/%d) mismatches %s date %s", rec.Kind, rec.EventTs.Micros(), rec.AvailableTs.Micros(), calendar, rec.Date.ISO())
	}
	return nil
}

func barRecordToFact(rec StreamRecord, ts timeline.Timestamps) (timeline.Fact, error) {
	if rec.Bar == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"bar\" requires only bar payload")
	}
	mkt, err := ParseMarket(rec.Market)
	if err != nil {
		return timeline.Fact{}, err
	}
	if err := validateBarSymbolAndTS(rec, mkt); err != nil {
		return timeline.Fact{}, err
	}
	if err := validateStreamBarOHLC(rec.Bar, rec.Symbol, rec.Date); err != nil {
		return timeline.Fact{}, err
	}
	b := rec.Bar
	return timeline.Fact{
		TS: ts, Symbol: rec.Symbol, Kind: timeline.FactBar,
		Payload: pit.MarketBar{
			Date: rec.Date, Symbol: rec.Symbol, Market: mkt, Interval: b.Interval, Session: b.Session,
			BarStartUs: b.BarStartUs, RawOpen: b.RawOpen, RawHigh: b.RawHigh, RawLow: b.RawLow,
			RawClose: b.RawClose, PrevClose: b.PrevClose, Volume: b.Volume, IsHalted: b.IsHalted,
			IsVITriggered: b.IsVITriggered, IsDelisted: b.IsDelisted, VerifiedRaw: b.VerifiedRaw,
		},
	}, nil
}
