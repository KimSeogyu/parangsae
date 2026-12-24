package streamjsonl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const EOD1800OffsetMicros timeline.UtcMicros = 9 * 3600 * 1_000_000

func kindRank(kind string) int {
	switch kind {
	case "corp_action":
		return 1
	case "bar":
		return 2
	case "disclosure":
		return 3
	case "fundamental":
		return 4
	case "series":
		return 5
	case "order_book_l2":
		return 6
	case "quote_l1":
		return 7
	case "trade_tick":
		return 8
	default:
		return 9
	}
}

func detailKey(rec Record) string {
	switch rec.Kind {
	case "disclosure":
		if rec.Disclosure != nil {
			return rec.Disclosure.RceptNo
		}
	case "corp_action":
		if rec.CorpAction != nil {
			return fmt.Sprintf("%s:%s:%d", rec.CorpAction.ActionKind, rec.CorpAction.EntitlementSymbol, rec.CorpAction.TaxBps.Int64())
		}
	case "fundamental":
		if rec.Fundamental != nil {
			f := rec.Fundamental
			return fmt.Sprintf("%s|%08d|%08d|%s|%s", f.Metric, f.PeriodEnd.Int(), f.PeriodStart.Int(), f.ReportCode, f.FilingID)
		}
	case "series":
		if rec.Series != nil {
			s := rec.Series
			return fmt.Sprintf("%s|%08d|%s|%d|%d", s.Series, rec.Date.Int(), s.RevisionID, s.Value, s.ScaleExp)
		}
	default:
		return bookDetailKey(rec)
	}
	return ""
}

func timestampMarket(raw string) instrument.Market {
	mkt, err := instrument.ParseMarket(raw)
	if err != nil {
		return 0
	}
	return mkt
}

func canonicalTimestampForRecord(rec *Record) timeline.UtcMicros {
	mkt := timestampMarket(rec.Market)
	switch rec.Kind {
	case "corp_action":
		if mkt == instrument.MarketUS {
			return rec.Date.USMarketOpenMicros()
		}
		return rec.Date.KSTMarketOpenMicros()
	case "bar":
		return instrument.DailyBarCloseMicros(rec.Date, mkt)
	case "disclosure":
		if rec.Disclosure != nil && rec.Disclosure.TimeSource == "" {
			cp := *rec.Disclosure
			cp.TimeSource = opendart.TimeSourceEstimatedEOD1800KST
			rec.Disclosure = &cp
		}
		return rec.Date.KSTMarketOpenMicros() + EOD1800OffsetMicros
	case "trade_tick", "quote_l1", "order_book_l2":
		if us := bookRecordPayloadTimestamp(*rec); us > 0 {
			return us
		}
		return instrument.DailyBarCloseMicros(rec.Date, mkt)
	default:
		return 0
	}
}

func fillCanonicalTimestamps(rec Record) Record {
	hasZeroTS := rec.EventTs.Micros() == 0 && rec.AvailableTs.Micros() == 0 && rec.ReceivedTs.Micros() == 0
	if rec.Date.IsZero() || !hasZeroTS {
		if rec.ReceivedTs.Micros() == 0 && rec.AvailableTs.Micros() > 0 {
			rec.ReceivedTs = timeline.NewReceivedTs(rec.AvailableTs.Micros())
		}
		return rec
	}
	if us := canonicalTimestampForRecord(&rec); us > 0 {
		rec.EventTs = timeline.NewEventTs(us)
		rec.AvailableTs = timeline.NewAvailableTs(us)
		rec.ReceivedTs = timeline.NewReceivedTs(us)
	}
	return rec
}

func recordLess(a, b Record) bool {
	if a.AvailableTs.Micros() != b.AvailableTs.Micros() {
		return a.AvailableTs.Micros() < b.AvailableTs.Micros()
	}
	if a.EventTs.Micros() != b.EventTs.Micros() {
		return a.EventTs.Micros() < b.EventTs.Micros()
	}
	ra, rb := kindRank(a.Kind), kindRank(b.Kind)
	if ra != rb {
		return ra < rb
	}
	if a.Symbol != b.Symbol {
		return a.Symbol < b.Symbol
	}
	return detailKey(a) < detailKey(b)
}

func canonicalDisclosureSubmissionDate(rec Record) Record {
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
		rec.EventTs = timeline.NewEventTs(submitted.KSTMarketOpenMicros() + EOD1800OffsetMicros)
	}
	rec.Date = submitted
	return rec
}

func EncodeRecords(records []Record) ([]byte, error) {
	sorted := make([]Record, len(records))
	for i, r := range records {
		sorted[i] = canonicalDisclosureSubmissionDate(fillCanonicalTimestamps(r))
	}
	sort.SliceStable(sorted, func(i, j int) bool { return recordLess(sorted[i], sorted[j]) })
	items := make([]item, len(sorted))
	for i, rec := range sorted {
		items[i] = item{line: i + 1, rec: rec}
	}
	prepareItems(items, false)
	builder := newFactBuilder()
	var buf bytes.Buffer
	for i := range items {
		if _, err := builder.commit(&items[i], uint64(i+1)); err != nil {
			return nil, fmt.Errorf("record %d: %w", items[i].line, err)
		}
		line, err := json.Marshal(items[i].rec)
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", items[i].line, err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}
