package streamjsonl

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func parseOptionalMarket(raw string) (instrument.Market, error) {
	if raw == "" {
		return 0, nil
	}
	return instrument.ParseMarket(raw)
}

func optionalMarketName(market instrument.Market) (string, error) {
	if market == 0 {
		return "", nil
	}
	return instrument.FormatMarket(market)
}

func validateSymbol(sym string) error {
	if len(sym) == 0 || len(sym) > 32 {
		return fmt.Errorf("%w: %q", instrument.ErrInvalidSymbol, sym)
	}
	first := sym[0]
	if (first < '0' || first > '9') && (first < 'A' || first > 'Z') {
		return fmt.Errorf("%w: %q", instrument.ErrInvalidSymbol, sym)
	}
	for i := 0; i < len(sym); i++ {
		ch := sym[i]
		isDigit := ch >= '0' && ch <= '9'
		isUpper := ch >= 'A' && ch <= 'Z'
		if !isDigit && !isUpper && ch != '.' && ch != '_' && ch != '-' {
			return fmt.Errorf("%w: %q", instrument.ErrInvalidSymbol, sym)
		}
	}
	return nil
}

func validateOptionalSymbolForMarket(sym string, mkt instrument.Market) error {
	if instrument.IsKRXExchangeMarket(mkt) {
		return opendart.ValidateKRXSymbol(sym)
	}
	return validateSymbol(sym)
}

func calendarName(mkt instrument.Market) string {
	switch mkt {
	case instrument.MarketUS:
		return "US"
	case instrument.MarketCryptoSpot, instrument.MarketCryptoPerp:
		return "UTC"
	default:
		return "KST"
	}
}

func validateSessionTimestamps(rec Record, mkt instrument.Market) error {
	date, calendar := instrument.DateAt(rec.EventTs.Micros(), mkt), calendarName(mkt)
	beforeOpen := false
	if mkt == instrument.MarketUS {
		calendar = "US session"
		isIntradayBar := rec.Bar != nil && rec.Bar.Interval != instrument.Interval1D
		beforeOpen = !isIntradayBar && rec.EventTs.Micros() < rec.Date.USMarketOpenMicros()
	}
	if date != rec.Date || beforeOpen {
		return fmt.Errorf("%s timestamp (%d/%d) mismatches %s date %s", rec.Kind, rec.EventTs.Micros(), rec.AvailableTs.Micros(), calendar, rec.Date.ISO())
	}
	return nil
}

func fundamentalRecordToFact(rec Record, ts timeline.Timestamps) (timeline.Fact, error) {
	if rec.Fundamental == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"fundamental\" requires only fundamental payload")
	}
	mkt, err := parseOptionalMarket(rec.Market)
	if err != nil {
		return timeline.Fact{}, err
	}
	if err := validateOptionalSymbolForMarket(rec.Symbol, mkt); err != nil {
		return timeline.Fact{}, err
	}
	if timeline.DateFromKSTMicros(rec.AvailableTs.Micros()) != rec.Date {
		return timeline.Fact{}, fmt.Errorf("fundamental available_ts (%d) mismatches KST date %s", rec.AvailableTs.Micros(), rec.Date.ISO())
	}
	sf := rec.Fundamental
	if sf.PeriodEnd.IsZero() || sf.PeriodEnd.Year() < 1990 {
		return timeline.Fact{}, fmt.Errorf("fundamental period_end %s out of valid range", sf.PeriodEnd.ISO())
	}
	if sf.PeriodEnd.After(rec.Date) {
		return timeline.Fact{}, fmt.Errorf("fundamental period_end %s exceeds filing date %s", sf.PeriodEnd.ISO(), rec.Date.ISO())
	}
	if rec.EventTs.Micros() < sf.PeriodEnd.KSTDayStartMicros() {
		return timeline.Fact{}, fmt.Errorf("fundamental event_ts (%d) precedes period_end %s", rec.EventTs.Micros(), sf.PeriodEnd.ISO())
	}
	normRec, err := pit.ValidateFundamentalRecord(pit.FundamentalRecord{
		Symbol: rec.Symbol, Metric: sf.Metric, PeriodStart: sf.PeriodStart, PeriodEnd: sf.PeriodEnd,
		ReportCode: sf.ReportCode, FilingID: sf.FilingID, Unit: sf.Unit, Value: sf.Value,
		ScaleExp: sf.ScaleExp, AvailableTs: rec.AvailableTs,
	})
	if err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{TS: ts, Symbol: rec.Symbol, Kind: timeline.FactFundamental, Payload: normRec}, nil
}

func seriesRecordToFact(rec Record, ts timeline.Timestamps) (timeline.Fact, error) {
	if rec.Series == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"series\" requires only series payload")
	}
	mkt, err := parseOptionalMarket(rec.Market)
	if err != nil {
		return timeline.Fact{}, err
	}
	if rec.Symbol != "" {
		if err := validateOptionalSymbolForMarket(rec.Symbol, mkt); err != nil {
			return timeline.Fact{}, err
		}
	}
	if rec.EventTs.Micros() < rec.Date.KSTDayStartMicros() {
		return timeline.Fact{}, fmt.Errorf("series event_ts (%d) precedes date %s", rec.EventTs.Micros(), rec.Date.ISO())
	}
	if rec.AvailableTs.Micros() < rec.Date.KSTDayStartMicros() {
		return timeline.Fact{}, fmt.Errorf("series available_ts (%d) precedes date %s", rec.AvailableTs.Micros(), rec.Date.ISO())
	}
	ss := rec.Series
	normRec, err := pit.ValidateSeriesRecord(pit.SeriesRecord{
		Date: rec.Date, Series: ss.Series, Symbol: rec.Symbol, Unit: ss.Unit,
		Value: ss.Value, ScaleExp: ss.ScaleExp, RevisionID: ss.RevisionID, AvailableTs: rec.AvailableTs,
	})
	if err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{TS: ts, Symbol: rec.Symbol, Kind: timeline.FactSeries, Payload: normRec}, nil
}

func checkRecord(rec Record) (timeline.Fact, event.Parser, error) {
	if rec.Date.IsZero() {
		return timeline.Fact{}, nil, timeline.ErrInvalidDate
	}
	if rec.EventTs.Micros() <= 0 {
		return timeline.Fact{}, nil, timeline.ErrInvalidTimestamp
	}
	if rec.AvailableTs.Micros() < rec.EventTs.Micros() {
		return timeline.Fact{}, nil, timeline.ErrAcausalTimestamp
	}
	if rec.ReceivedTs.Micros() < rec.AvailableTs.Micros() {
		return timeline.Fact{}, nil, fmt.Errorf("received_ts (%d) precedes available_ts (%d)", rec.ReceivedTs.Micros(), rec.AvailableTs.Micros())
	}
	ts := rec.timestamps()
	switch rec.Kind {
	case "bar":
		fact, err := barRecordToFact(rec, ts)
		return fact, nil, err
	case "disclosure":
		parser, err := checkDisclosureRecord(rec)
		return timeline.Fact{}, parser, err
	case "corp_action":
		fact, err := corpActionRecordToFact(rec, ts)
		return fact, nil, err
	case "fundamental":
		fact, err := fundamentalRecordToFact(rec, ts)
		return fact, nil, err
	case "series":
		fact, err := seriesRecordToFact(rec, ts)
		return fact, nil, err
	case "trade_tick":
		fact, err := tradeTickRecordToFact(rec, ts)
		return fact, nil, err
	case "quote_l1":
		fact, err := quoteL1RecordToFact(rec, ts)
		return fact, nil, err
	case "order_book_l2":
		fact, err := orderBookL2RecordToFact(rec, ts)
		return fact, nil, err
	default:
		return timeline.Fact{}, nil, fmt.Errorf("unknown stream record kind %q", rec.Kind)
	}
}

func (r Record) Fact() (timeline.Fact, error) {
	fact, parser, err := checkRecord(r)
	if err != nil || parser == nil {
		return fact, err
	}
	return parseDisclosure(r, parser)
}
