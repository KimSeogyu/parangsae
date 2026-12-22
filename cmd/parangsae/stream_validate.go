package main

import (
	"fmt"

	"parangsae/internal/event/rights"
	"parangsae/internal/event/tender"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

func isMalformedTenderOffer(doc tender.OfferDoc) bool {
	return !doc.IsShareSwap && doc.OfferPrice.IsZero() && doc.TargetShares.IsZero() &&
		doc.StartDate.IsZero() && doc.Condition == tender.ConditionUnknown
}

func isMalformedTenderResult(doc tender.ResultDoc) bool {
	return !doc.WasCancelled && doc.OfferPrice.IsZero() && doc.TargetShares.IsZero() &&
		doc.TenderedShares.IsZero() && doc.BoughtShares.IsZero()
}

func isMalformedRightsOffering(doc rights.RightsOfferingDoc) bool {
	return !doc.IsWithdrawn && doc.Method == rights.MethodUnknown && doc.NewShares.IsZero() &&
		doc.IssuePrice.IsZero() && doc.RecordDate.IsZero()
}

func validateTenderOrRightsDetail(detail any) (bool, error) {
	switch doc := detail.(type) {
	case tender.OfferDoc:
		if isMalformedTenderOffer(doc) {
			return true, fmt.Errorf("malformed tender offer disclosure %s", doc.RceptNo)
		}
		return true, nil
	case tender.ResultDoc:
		if isMalformedTenderResult(doc) {
			return true, fmt.Errorf("malformed tender result disclosure %s", doc.RceptNo)
		}
		return true, nil
	case rights.RightsOfferingDoc:
		if isMalformedRightsOffering(doc) {
			return true, fmt.Errorf("malformed rights offering disclosure %s", doc.RceptNo)
		}
		return true, nil
	}
	return false, nil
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
		minUs := rec.Date.KSTDayStartMicros()
		if rec.EventTs.Micros() < minUs || rec.AvailableTs.Micros() < minUs || timeline.DateFromKSTMicros(rec.EventTs.Micros()) != rec.Date {
			return fmt.Errorf("bar timestamp (%d/%d) mismatches KST date %s", rec.EventTs.Micros(), rec.AvailableTs.Micros(), rec.Date.ISO())
		}
		return nil
	}
	if err := validateStreamSymbol(rec.Symbol); err != nil {
		return err
	}
	minUs := rec.Date.USMarketOpenMicros()
	if rec.EventTs.Micros() < minUs || rec.AvailableTs.Micros() < minUs || timeline.DateFromNYMicros(rec.EventTs.Micros()) != rec.Date {
		return fmt.Errorf("bar timestamp (%d/%d) mismatches US session date %s", rec.EventTs.Micros(), rec.AvailableTs.Micros(), rec.Date.ISO())
	}
	return nil
}

func barRecordToFact(rec StreamRecord, ts timeline.Timestamps, seq uint64) (timeline.Fact, error) {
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
		TS: ts, Seq: seq, Symbol: rec.Symbol, Kind: timeline.FactBar,
		Payload: pit.MarketBar{
			Date: rec.Date, Symbol: rec.Symbol, Market: mkt, Interval: b.Interval, Session: b.Session,
			BarStartUs: b.BarStartUs, RawOpen: b.RawOpen, RawHigh: b.RawHigh, RawLow: b.RawLow,
			RawClose: b.RawClose, PrevClose: b.PrevClose, Volume: b.Volume, IsHalted: b.IsHalted,
			IsVITriggered: b.IsVITriggered, IsDelisted: b.IsDelisted, VerifiedRaw: b.VerifiedRaw,
		},
	}, nil
}
