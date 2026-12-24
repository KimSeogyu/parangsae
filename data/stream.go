// Package data provides zero-API-key market data loaders and canonical bitemporal JSONL writers.
//
// Loaders round the prices, quantities, and funding rates of CSV, Yahoo, and flat L2 JSONL input to
// 8 decimals, half away from zero, in both plain and exponent notation. They reject nonzero values
// that would round to zero, magnitudes above 92233720368.54775807, and commas that are not
// thousands separators. Canonical JSONL records are read exactly: a price or quantity with more
// than 8 decimals or in exponent notation is an error.
//
// Every loader reads a time of its input by the same rules:
//   - A date without a time of day, such as 2024-01-02, names a daily session of the market.
//   - A time without a zone, such as 2024-01-02 09:30:00, is the local time of the market: Korea Standard
//     Time for KRX markets, New York time with daylight saving for US, and UTC for crypto markets. A
//     time that New York skips or repeats when its clocks change is an error.
//   - A time with an offset, such as 2024-01-02T09:30:00-05:00, is that instant. In both forms a T or a
//     space separates the date from the time.
//   - An integer that is not a YYYYMMDD date is a Unix epoch in seconds, milliseconds or microseconds,
//     so 2024010209 is a second of the year 2034 and not an hour of 2024-01-02. An epoch before 1980
//     is an error, and so is one in nanoseconds.
//   - A date or time after the year 2099 is an error in every form.
package data

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intforward "github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	intledger "github.com/KimSeogyu/parangsae/internal/ledger"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

var (
	// ErrInvalidCSV indicates malformed CSV headers, rows, or OHLC values.
	ErrInvalidCSV = errors.New("data: invalid CSV input")

	// ErrFetchFailed indicates a network or API failure during remote data retrieval.
	ErrFetchFailed = errors.New("data: remote fetch failed")

	// ErrUnsupportedFormat indicates an unknown or unsupported data format or fact payload.
	ErrUnsupportedFormat = errors.New("data: unsupported format or payload")
)

type streamRecordJSON struct {
	Kind        string                 `json:"kind"`
	Date        timeline.Date          `json:"date"`
	EventTs     timeline.EventTs       `json:"event_ts"`
	AvailableTs timeline.AvailableTs   `json:"available_ts"`
	ReceivedTs  timeline.ReceivedTs    `json:"received_ts"`
	Symbol      string                 `json:"symbol"`
	Market      string                 `json:"market,omitempty"`
	Bar         *streamBarJSON         `json:"bar,omitempty"`
	CorpAction  *streamCorpActionJSON  `json:"corp_action,omitempty"`
	Fundamental *streamFundamentalJSON `json:"fundamental,omitempty"`
	Series      *streamSeriesJSON      `json:"series,omitempty"`
	TradeTick   *streamTradeTickJSON   `json:"trade_tick,omitempty"`
	QuoteL1     *streamQuoteL1JSON     `json:"quote_l1,omitempty"`
	OrderBookL2 *streamOrderBookL2JSON `json:"order_book_l2,omitempty"`
}

type streamBarJSON struct {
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

type streamCorpActionJSON struct {
	ActionKind        string      `json:"action_kind"`
	Num               int64       `json:"num,omitempty"`
	Den               int64       `json:"den,omitempty"`
	CashPerShare      fixed.Price `json:"cash_per_share,omitempty"`
	TaxBps            fixed.Bps   `json:"tax_bps,omitempty"`
	EntitlementSymbol string      `json:"entitlement_symbol,omitempty"`
}

type streamFundamentalJSON struct {
	Metric      string            `json:"metric"`
	PeriodStart timeline.Date     `json:"period_start,omitempty"`
	PeriodEnd   timeline.Date     `json:"period_end"`
	ReportCode  string            `json:"report_code"`
	FilingID    string            `json:"filing_id,omitempty"`
	Unit        intpit.MetricUnit `json:"unit"`
	Value       int64             `json:"value"`
	ScaleExp    int8              `json:"scale_exp,omitempty"`
}

type streamSeriesJSON struct {
	Series     string            `json:"series"`
	Unit       intpit.MetricUnit `json:"unit"`
	Value      int64             `json:"value"`
	ScaleExp   int8              `json:"scale_exp,omitempty"`
	RevisionID string            `json:"revision_id,omitempty"`
}

// WriteStreamJSONL encodes stream into canonical bitemporal JSONL lines at path. A bar of a KRX market
// whose symbol is not six digits or capital letters is an error, because no command could read it back.
func WriteStreamJSONL(path string, stream *timeline.Stream) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("%w: empty output path", ErrUnsupportedFormat)
	}
	if stream == nil {
		return fmt.Errorf("%w: nil stream", ErrUnsupportedFormat)
	}
	var buf bytes.Buffer
	lastAv, ok := stream.LastAvailable()
	if ok {
		cur := stream.Cursor()
		endDT := timeline.NewDecisionTime(lastAv.Micros())
		for {
			cf, hasNext := cur.NextAt(endDT)
			if !hasNext {
				break
			}
			rec, err := factToStreamRecord(cf.Value())
			if err != nil {
				return err
			}
			line, err := json.Marshal(rec)
			if err != nil {
				return err
			}
			buf.Write(line)
			buf.WriteByte('\n')
		}
	}
	return intforward.WriteFileAtomic(path, buf.Bytes(), 0o600)
}

func factToStreamRecord(f timeline.Fact) (streamRecordJSON, error) {
	base := streamRecordJSON{
		EventTs:     f.TS.Event,
		AvailableTs: f.TS.Available,
		ReceivedTs:  f.TS.Received,
		Symbol:      f.Symbol,
	}
	if base.ReceivedTs.Micros() == 0 {
		base.ReceivedTs = timeline.NewReceivedTs(f.TS.Available.Micros())
	}
	if rec, ok, err := bookFactToStreamRecord(base, f.Payload); ok {
		return rec, err
	}
	return coreFactToStreamRecord(base, f.Payload)
}

func coreFactToStreamRecord(base streamRecordJSON, payload any) (streamRecordJSON, error) {
	switch p := payload.(type) {
	case intpit.MarketBar:
		return barFactRecord(base, p)
	case *intpit.MarketBar:
		if p == nil {
			return streamRecordJSON{}, fmt.Errorf("%w: nil bar payload", ErrUnsupportedFormat)
		}
		return barFactRecord(base, *p)
	case intpit.SeriesRecord:
		return seriesFactRecord(base, p), nil
	case *intpit.SeriesRecord:
		if p == nil {
			return streamRecordJSON{}, fmt.Errorf("%w: nil series payload", ErrUnsupportedFormat)
		}
		return seriesFactRecord(base, *p), nil
	case intpit.FundamentalRecord:
		return fundamentalFactRecord(base, p), nil
	case *intpit.FundamentalRecord:
		if p == nil {
			return streamRecordJSON{}, fmt.Errorf("%w: nil fundamental payload", ErrUnsupportedFormat)
		}
		return fundamentalFactRecord(base, *p), nil
	case intledger.CorpAction:
		return corpActionFactRecord(base, p)
	case *intledger.CorpAction:
		if p == nil {
			return streamRecordJSON{}, fmt.Errorf("%w: nil corp action payload", ErrUnsupportedFormat)
		}
		return corpActionFactRecord(base, *p)
	default:
		return streamRecordJSON{}, fmt.Errorf("%w: %T", ErrUnsupportedFormat, payload)
	}
}

func barFactRecord(base streamRecordJSON, bar intpit.MarketBar) (streamRecordJSON, error) {
	mktStr, err := formatMarket(bar.Market)
	if err != nil {
		return streamRecordJSON{}, err
	}
	if instrument.IsKRXExchangeMarket(bar.Market) {
		if err := opendart.ValidateKRXSymbol(bar.Symbol); err != nil {
			return streamRecordJSON{}, err
		}
	}
	base.Kind = "bar"
	base.Date = bar.Date
	base.Symbol = bar.Symbol
	base.Market = mktStr
	base.Bar = &streamBarJSON{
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
	return base, nil
}

func seriesFactRecord(base streamRecordJSON, sr intpit.SeriesRecord) streamRecordJSON {
	base.Kind = "series"
	base.Date = sr.Date
	base.Symbol = sr.Symbol
	base.Series = &streamSeriesJSON{
		Series:     sr.Series,
		Unit:       sr.Unit,
		Value:      sr.Value,
		ScaleExp:   sr.ScaleExp,
		RevisionID: sr.RevisionID,
	}
	return base
}

func fundamentalFactRecord(base streamRecordJSON, fr intpit.FundamentalRecord) streamRecordJSON {
	base.Kind = "fundamental"
	base.Date = timeline.DateFromKSTMicros(base.AvailableTs.Micros())
	base.Symbol = fr.Symbol
	base.Fundamental = &streamFundamentalJSON{
		Metric:      fr.Metric,
		PeriodStart: fr.PeriodStart,
		PeriodEnd:   fr.PeriodEnd,
		ReportCode:  fr.ReportCode,
		FilingID:    fr.FilingID,
		Unit:        fr.Unit,
		Value:       fr.Value,
		ScaleExp:    fr.ScaleExp,
	}
	return base
}

func corpActionFactRecord(base streamRecordJSON, ca intledger.CorpAction) (streamRecordJSON, error) {
	mktStr := ""
	if ca.Market != 0 {
		var err error
		mktStr, err = formatMarket(ca.Market)
		if err != nil {
			return streamRecordJSON{}, err
		}
	}
	kindStr, err := formatCorpActionKind(ca.Kind)
	if err != nil {
		return streamRecordJSON{}, err
	}
	base.Kind = "corp_action"
	base.Date = ca.Date
	base.Symbol = ca.Symbol
	base.Market = mktStr
	base.CorpAction = &streamCorpActionJSON{
		ActionKind:        kindStr,
		Num:               ca.Num,
		Den:               ca.Den,
		CashPerShare:      ca.CashPerShare,
		TaxBps:            ca.TaxBps,
		EntitlementSymbol: ca.EntitlementSymbol,
	}
	return base, nil
}

func formatCorpActionKind(k intledger.CorpActionKind) (string, error) {
	switch k {
	case intledger.CorpSplit:
		return "SPLIT", nil
	case intledger.CorpCashDividend:
		return "CASH_DIVIDEND", nil
	case intledger.CorpRightsEntitlement:
		return "RIGHTS_ENTITLEMENT", nil
	case intledger.CorpRightsExercise:
		return "RIGHTS_EXERCISE", nil
	case intledger.CorpDelist:
		return "DELIST", nil
	default:
		return "", fmt.Errorf("%w: corp action kind %d", ErrUnsupportedFormat, k)
	}
}

func formatMarket(m instrument.Market) (string, error) {
	return instrument.FormatMarket(m)
}
