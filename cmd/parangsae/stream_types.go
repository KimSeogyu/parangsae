package main

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	maxStreamJSONLLineBytes                    = 160 << 20
	streamDecodeWindowBytes                    = 4 << 20
	eod1800OffsetMicros     timeline.UtcMicros = 9 * 3600 * 1_000_000
)

type StreamRecord struct {
	Kind        string               `json:"kind"`
	Date        timeline.Date        `json:"date"`
	EventTs     timeline.EventTs     `json:"event_ts"`
	AvailableTs timeline.AvailableTs `json:"available_ts"`
	ReceivedTs  timeline.ReceivedTs  `json:"received_ts"`
	Symbol      string               `json:"symbol"`
	Market      string               `json:"market,omitempty"`
	Bar         *StreamBar           `json:"bar,omitempty"`
	Disclosure  *StreamDisclosure    `json:"disclosure,omitempty"`
	CorpAction  *StreamCorpAction    `json:"corp_action,omitempty"`
	Fundamental *StreamFundamental   `json:"fundamental,omitempty"`
	Series      *StreamSeries        `json:"series,omitempty"`
	TradeTick   *StreamTradeTick     `json:"trade_tick,omitempty"`
	QuoteL1     *StreamQuoteL1       `json:"quote_l1,omitempty"`
	OrderBookL2 *StreamOrderBookL2   `json:"order_book_l2,omitempty"`
}

func (r StreamRecord) payloadCount() int {
	n := 0
	for _, set := range []bool{
		r.Bar != nil,
		r.Disclosure != nil,
		r.CorpAction != nil,
		r.Fundamental != nil,
		r.Series != nil,
		r.TradeTick != nil,
		r.QuoteL1 != nil,
		r.OrderBookL2 != nil,
	} {
		if set {
			n++
		}
	}
	return n
}

func (r StreamRecord) timestamps() timeline.Timestamps {
	return timeline.Timestamps{Event: r.EventTs, Available: r.AvailableTs, Received: r.ReceivedTs}
}

type StreamBar struct {
	RawOpen       fixed.Price            `json:"raw_open"`
	RawHigh       fixed.Price            `json:"raw_high"`
	RawLow        fixed.Price            `json:"raw_low"`
	RawClose      fixed.Price            `json:"raw_close"`
	PrevClose     fixed.Price            `json:"prev_close"`
	Volume        fixed.Qty              `json:"volume"`
	IsHalted      bool                   `json:"is_halted"`
	IsDelisted    bool                   `json:"is_delisted"`
	VerifiedRaw   bool                   `json:"verified_raw"`
	Interval      instrument.BarInterval `json:"interval,omitempty"`
	Session       instrument.Session     `json:"session,omitempty"`
	BarStartUs    timeline.UtcMicros     `json:"bar_start_us,omitempty"`
	IsVITriggered bool                   `json:"is_vi_triggered,omitempty"`
}

type StreamDisclosure struct {
	Family     event.Family `json:"family"`
	RceptNo    string       `json:"rcept_no"`
	Supersedes string       `json:"supersedes,omitempty"`
	CorpCode   string       `json:"corp_code,omitempty"`
	CorpName   string       `json:"corp_name,omitempty"`
	ReportName string       `json:"report_name"`
	PlainText  string       `json:"plain_text"`
	TimeSource string       `json:"time_source"`
}

type StreamCorpAction struct {
	ActionKind        string      `json:"action_kind"`
	Num               int64       `json:"num,omitempty"`
	Den               int64       `json:"den,omitempty"`
	CashPerShare      fixed.Price `json:"cash_per_share,omitempty"`
	TaxBps            fixed.Bps   `json:"tax_bps,omitempty"`
	EntitlementSymbol string      `json:"entitlement_symbol,omitempty"`
	Provenance        string      `json:"provenance,omitempty"`
}

type StreamFundamental struct {
	Metric      string         `json:"metric"`
	PeriodStart timeline.Date  `json:"period_start,omitempty"`
	PeriodEnd   timeline.Date  `json:"period_end"`
	ReportCode  string         `json:"report_code"`
	FilingID    string         `json:"filing_id,omitempty"`
	Unit        pit.MetricUnit `json:"unit"`
	Value       int64          `json:"value"`
	ScaleExp    int8           `json:"scale_exp,omitempty"`
}

type StreamSeries struct {
	Series     string         `json:"series"`
	Unit       pit.MetricUnit `json:"unit"`
	Value      int64          `json:"value"`
	ScaleExp   int8           `json:"scale_exp,omitempty"`
	RevisionID string         `json:"revision_id,omitempty"`
}

func FormatMarket(m instrument.Market) (string, error) {
	switch m {
	case instrument.MarketKRXKOSPI:
		return "KRX_KOSPI", nil
	case instrument.MarketKRXKOSDAQ:
		return "KRX_KOSDAQ", nil
	case instrument.MarketKRXETF:
		return "KRX_ETF", nil
	case instrument.MarketUS:
		return "US", nil
	default:
		return "", fmt.Errorf("%w: %d", instrument.ErrInvalidMarket, m)
	}
}

func ParseMarket(raw string) (instrument.Market, error) {
	switch strings.TrimSpace(raw) {
	case "KRX_KOSPI":
		return instrument.MarketKRXKOSPI, nil
	case "KRX_KOSDAQ":
		return instrument.MarketKRXKOSDAQ, nil
	case "KRX_ETF":
		return instrument.MarketKRXETF, nil
	case "US":
		return instrument.MarketUS, nil
	default:
		return 0, fmt.Errorf("%w: %q", instrument.ErrInvalidMarket, raw)
	}
}

func streamKindRank(kind string) int {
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

func streamRecordDetailKey(rec StreamRecord) string {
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
		return bookStreamDetailKey(rec)
	}
	return ""
}

func validateStreamSymbol(sym string) error {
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

func barToStreamRecord(bar pit.MarketBar) (StreamRecord, error) {
	mktStr, err := FormatMarket(bar.Market)
	if err != nil {
		return StreamRecord{}, err
	}
	closeUs := bar.Date.KSTMarketCloseMicros()
	if bar.Market == instrument.MarketUS {
		closeUs = bar.Date.USMarketCloseMicros()
	}
	return StreamRecord{
		Kind:        "bar",
		Date:        bar.Date,
		EventTs:     timeline.NewEventTs(closeUs),
		AvailableTs: timeline.NewAvailableTs(closeUs),
		ReceivedTs:  timeline.NewReceivedTs(closeUs),
		Symbol:      bar.Symbol,
		Market:      mktStr,
		Bar: &StreamBar{
			RawOpen:     bar.RawOpen,
			RawHigh:     bar.RawHigh,
			RawLow:      bar.RawLow,
			RawClose:    bar.RawClose,
			PrevClose:   bar.PrevClose,
			Volume:      bar.Volume,
			IsHalted:    bar.IsHalted,
			IsDelisted:  bar.IsDelisted,
			VerifiedRaw: bar.VerifiedRaw,
		},
	}, nil
}

func isUSRecordMarket(market string) bool {
	if market == "" {
		return false
	}
	mkt, err := ParseMarket(market)
	return err == nil && mkt == instrument.MarketUS
}

func marketCloseMicrosForDate(d timeline.Date, isUS bool) timeline.UtcMicros {
	if isUS {
		return d.USMarketCloseMicros()
	}
	return d.KSTMarketCloseMicros()
}

func canonicalTimestampForRecord(rec *StreamRecord) timeline.UtcMicros {
	isUS := isUSRecordMarket(rec.Market)
	switch rec.Kind {
	case "corp_action":
		if isUS {
			return rec.Date.USMarketOpenMicros()
		}
		return rec.Date.KSTMarketOpenMicros()
	case "bar":
		return marketCloseMicrosForDate(rec.Date, isUS)
	case "disclosure":
		if rec.Disclosure != nil && rec.Disclosure.TimeSource == "" {
			cp := *rec.Disclosure
			cp.TimeSource = opendart.TimeSourceEstimatedEOD1800KST
			rec.Disclosure = &cp
		}
		return rec.Date.KSTMarketOpenMicros() + eod1800OffsetMicros
	case "trade_tick", "quote_l1", "order_book_l2":
		if us := bookRecordPayloadTimestamp(*rec); us > 0 {
			return us
		}
		return marketCloseMicrosForDate(rec.Date, isUS)
	default:
		return 0
	}
}

func fillCanonicalStreamTimestamps(rec StreamRecord) StreamRecord {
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
