package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func parseOptionalMarket(raw string) (instrument.Market, error) {
	if raw == "" {
		return 0, nil
	}
	return ParseMarket(raw)
}

func validateOptionalSymbolForMarket(sym string, mkt instrument.Market) error {
	if instrument.IsKRXExchangeMarket(mkt) {
		return opendart.ValidateKRXSymbol(sym)
	}
	return validateStreamSymbol(sym)
}

func corpActionRecordToFact(rec StreamRecord, ts timeline.Timestamps) (timeline.Fact, error) {
	if rec.CorpAction == nil || rec.payloadCount() != 1 {
		return timeline.Fact{}, fmt.Errorf("kind \"corp_action\" requires only corp_action payload")
	}
	mkt, err := parseOptionalMarket(rec.Market)
	if err != nil {
		return timeline.Fact{}, err
	}
	if mkt == instrument.MarketUS {
		minUs := rec.Date.USMarketOpenMicros()
		if rec.EventTs.Micros() < minUs || rec.AvailableTs.Micros() < minUs || timeline.DateFromNYMicros(rec.EventTs.Micros()) != rec.Date {
			return timeline.Fact{}, fmt.Errorf("corp_action timestamp (%d/%d) mismatches US session date %s", rec.EventTs.Micros(), rec.AvailableTs.Micros(), rec.Date.ISO())
		}
	} else {
		minUs := rec.Date.KSTDayStartMicros()
		if rec.EventTs.Micros() < minUs || rec.AvailableTs.Micros() < minUs || timeline.DateFromKSTMicros(rec.EventTs.Micros()) != rec.Date {
			return timeline.Fact{}, fmt.Errorf("corp_action timestamp (%d/%d) mismatches KST date %s", rec.EventTs.Micros(), rec.AvailableTs.Micros(), rec.Date.ISO())
		}
	}
	if err := validateStreamSymbol(rec.Symbol); err != nil {
		return timeline.Fact{}, err
	}
	ca := rec.CorpAction
	actKind, err := validateCorpActionParams(rec.Symbol, ca)
	if err != nil {
		return timeline.Fact{}, err
	}
	return timeline.Fact{
		TS: ts, Symbol: rec.Symbol, Kind: timeline.FactCorpAction,
		Payload: ledger.CorpAction{
			Date: rec.Date, Symbol: rec.Symbol, Market: mkt, Kind: actKind, Num: ca.Num, Den: ca.Den,
			CashPerShare: ca.CashPerShare, TaxBps: ca.TaxBps, EntitlementSymbol: ca.EntitlementSymbol,
		},
	}, nil
}

func fundamentalRecordToFact(rec StreamRecord, ts timeline.Timestamps) (timeline.Fact, error) {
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

func seriesRecordToFact(rec StreamRecord, ts timeline.Timestamps) (timeline.Fact, error) {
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

func checkStreamRecord(rec StreamRecord) (timeline.Fact, event.Parser, error) {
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

func bookRecordPayloadTimestamp(rec StreamRecord) timeline.UtcMicros {
	switch {
	case rec.TradeTick != nil && rec.TradeTick.TimestampUs > 0:
		return rec.TradeTick.TimestampUs
	case rec.QuoteL1 != nil && rec.QuoteL1.TimestampUs > 0:
		return rec.QuoteL1.TimestampUs
	case rec.OrderBookL2 != nil && rec.OrderBookL2.TimestampUs > 0:
		return rec.OrderBookL2.TimestampUs
	default:
		return 0
	}
}

func bookStreamDetailKey(rec StreamRecord) string {
	switch rec.Kind {
	case "trade_tick":
		if rec.TradeTick != nil {
			t := rec.TradeTick
			return fmt.Sprintf("%s|%d|%d|%s", t.TradeID, t.Price.Ticks(), t.Qty.Ticks(), t.AggressorSide)
		}
	case "quote_l1":
		if rec.QuoteL1 != nil {
			q := rec.QuoteL1
			return fmt.Sprintf("%d|%d|%d|%d", q.BidPrice.Ticks(), q.BidQty.Ticks(), q.AskPrice.Ticks(), q.AskQty.Ticks())
		}
	case "order_book_l2":
		if rec.OrderBookL2 != nil {
			ob := rec.OrderBookL2
			return fmt.Sprintf("%t|%020d|%d|%d", ob.IsSnapshot, ob.Sequence, len(ob.Bids), len(ob.Asks))
		}
	}
	return ""
}

func streamRecordLess(a, b StreamRecord) bool {
	if a.AvailableTs.Micros() != b.AvailableTs.Micros() {
		return a.AvailableTs.Micros() < b.AvailableTs.Micros()
	}
	if a.EventTs.Micros() != b.EventTs.Micros() {
		return a.EventTs.Micros() < b.EventTs.Micros()
	}
	ra, rb := streamKindRank(a.Kind), streamKindRank(b.Kind)
	if ra != rb {
		return ra < rb
	}
	if a.Symbol != b.Symbol {
		return a.Symbol < b.Symbol
	}
	return streamRecordDetailKey(a) < streamRecordDetailKey(b)
}

func canonicalDisclosureSubmissionDate(rec StreamRecord) StreamRecord {
	if rec.Kind != "disclosure" || rec.Disclosure == nil || opendart.ValidateRceptNo(rec.Disclosure.RceptNo) != nil {
		return rec
	}
	submitted, err := timeline.ParseDate(rec.Disclosure.RceptNo[:8])
	if err != nil || !rec.Date.After(submitted) || rec.AvailableTs.Micros() < rec.EventTs.Micros() || rec.AvailableTs.Micros() < rec.Date.KSTDayStartMicros() {
		return rec
	}
	eventDay := timeline.DateFromKSTMicros(rec.EventTs.Micros())
	if eventDay != submitted && eventDay != rec.Date {
		return rec
	}
	if eventDay != submitted {
		rec.EventTs = timeline.NewEventTs(submitted.KSTMarketOpenMicros() + eod1800OffsetMicros)
	}
	rec.Date = submitted
	return rec
}

func WriteStreamJSONL(path string, records []StreamRecord) error {
	sorted := make([]StreamRecord, len(records))
	for i, r := range records {
		sorted[i] = canonicalDisclosureSubmissionDate(fillCanonicalStreamTimestamps(r))
	}
	sort.SliceStable(sorted, func(i, j int) bool { return streamRecordLess(sorted[i], sorted[j]) })
	items := make([]streamItem, len(sorted))
	for i, rec := range sorted {
		items[i] = streamItem{line: i + 1, rec: rec}
	}
	prepareStreamItems(items, false)
	builder := newStreamFactBuilder()
	var buf bytes.Buffer
	for i := range items {
		if _, err := builder.commit(&items[i], uint64(i+1)); err != nil {
			return fmt.Errorf("record %d: %w", items[i].line, err)
		}
		line, err := json.Marshal(items[i].rec)
		if err != nil {
			return fmt.Errorf("record %d: %w", items[i].line, err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return forward.WriteFileAtomic(path, buf.Bytes(), 0o600)
}
