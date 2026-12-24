package streamjsonl

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type OHLC struct {
	Open  fixed.Price
	High  fixed.Price
	Low   fixed.Price
	Close fixed.Price
}

func (b OHLC) Valid() bool {
	return !b.Open.IsZero() &&
		!b.High.IsZero() &&
		!b.Low.IsZero() &&
		!b.Close.IsZero() &&
		b.Low.Ticks() <= b.Open.Ticks() &&
		b.Open.Ticks() <= b.High.Ticks() &&
		b.Low.Ticks() <= b.Close.Ticks() &&
		b.Close.Ticks() <= b.High.Ticks()
}

func barPayload(bar pit.MarketBar) *Bar {
	return &Bar{
		RawOpen:       bar.RawOpen,
		RawHigh:       bar.RawHigh,
		RawLow:        bar.RawLow,
		RawClose:      bar.RawClose,
		PrevClose:     bar.PrevClose,
		Volume:        bar.Volume,
		IsHalted:      bar.IsHalted,
		IsDelisted:    bar.IsDelisted,
		VerifiedRaw:   bar.VerifiedRaw,
		Interval:      bar.Interval,
		Session:       bar.Session,
		BarStartUs:    bar.BarStartUs,
		IsVITriggered: bar.IsVITriggered,
	}
}

func BarRecord(bar pit.MarketBar) (Record, error) {
	market, err := instrument.FormatMarket(bar.Market)
	if err != nil {
		return Record{}, err
	}
	closeUs := instrument.DailyBarCloseMicros(bar.Date, bar.Market)
	return Record{
		Kind:        "bar",
		Date:        bar.Date,
		EventTs:     timeline.NewEventTs(closeUs),
		AvailableTs: timeline.NewAvailableTs(closeUs),
		ReceivedTs:  timeline.NewReceivedTs(closeUs),
		Symbol:      bar.Symbol,
		Market:      market,
		Bar:         barPayload(bar),
	}, nil
}

func validateBarOHLC(b *Bar, symbol string, dt timeline.Date) error {
	ohlc := OHLC{Open: b.RawOpen, High: b.RawHigh, Low: b.RawLow, Close: b.RawClose}
	if !b.IsHalted {
		if !ohlc.Valid() {
			return fmt.Errorf("invalid non-halted OHLC bounds for %s on %s", symbol, dt.ISO())
		}
		return nil
	}
	allZeroOHL := b.RawOpen.IsZero() && b.RawHigh.IsZero() && b.RawLow.IsZero()
	if !allZeroOHL && !ohlc.Valid() {
		return fmt.Errorf("invalid halted OHLC bounds for %s on %s", symbol, dt.ISO())
	}
	return nil
}

func validateBarSymbolAndTS(rec Record, mkt instrument.Market) error {
	if err := validateOptionalSymbolForMarket(rec.Symbol, mkt); err != nil {
		return err
	}
	return validateSessionTimestamps(rec, mkt)
}

func barRecordToFact(rec Record, ts timeline.Timestamps) (timeline.Fact, error) {
	if rec.Bar == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"bar\" requires only bar payload")
	}
	mkt, err := instrument.ParseMarket(rec.Market)
	if err != nil {
		return timeline.Fact{}, err
	}
	if err := validateBarSymbolAndTS(rec, mkt); err != nil {
		return timeline.Fact{}, err
	}
	if err := validateBarOHLC(rec.Bar, rec.Symbol, rec.Date); err != nil {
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
