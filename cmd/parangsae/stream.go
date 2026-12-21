package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"parangsae/internal/event"
	"parangsae/internal/event/buyback"
	"parangsae/internal/event/contract"
	"parangsae/internal/event/governance"
	"parangsae/internal/event/mezzanine"
	"parangsae/internal/event/ownership"
	"parangsae/internal/event/rights"
	"parangsae/internal/event/tender"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

const (
	maxStreamJSONLLineBytes                    = 160 << 20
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
}

func (r StreamRecord) payloadCount() int {
	n := 0
	if r.Bar != nil {
		n++
	}
	if r.Disclosure != nil {
		n++
	}
	if r.CorpAction != nil {
		n++
	}
	if r.Fundamental != nil {
		n++
	}
	if r.Series != nil {
		n++
	}
	return n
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
	default:
		return 6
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
	}
	return ""
}

func validateStreamSymbol(sym string) error {
	if len(sym) == 0 || len(sym) > 32 {
		return fmt.Errorf("%w: %q", instrument.ErrInvalidSymbol, sym)
	}
	first := sym[0]
	if !((first >= '0' && first <= '9') || (first >= 'A' && first <= 'Z')) {
		return fmt.Errorf("%w: %q", instrument.ErrInvalidSymbol, sym)
	}
	for i := 0; i < len(sym); i++ {
		ch := sym[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'A' && ch <= 'Z') || ch == '.' || ch == '_' || ch == '-') {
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

func corpActionToStreamRecord(act ledger.CorpAction, market instrument.Market) (StreamRecord, error) {
	var mktStr string
	if market != 0 {
		s, err := FormatMarket(market)
		if err != nil {
			return StreamRecord{}, err
		}
		mktStr = s
	}
	var actionKind string
	switch act.Kind {
	case ledger.CorpSplit:
		actionKind = "SPLIT"
	case ledger.CorpCashDividend:
		actionKind = "CASH_DIVIDEND"
	case ledger.CorpRightsEntitlement:
		actionKind = "RIGHTS_ENTITLEMENT"
	case ledger.CorpRightsExercise:
		actionKind = "RIGHTS_EXERCISE"
	case ledger.CorpDelist:
		actionKind = "DELIST"
	case ledger.CorpTenderProRata:
		actionKind = "TENDER_PRO_RATA"
	case ledger.CorpAppraisalLock:
		actionKind = "APPRAISAL_LOCK"
	case ledger.CorpAppraisalSettle:
		actionKind = "APPRAISAL_SETTLE"
	case ledger.CorpSpinOff:
		actionKind = "SPIN_OFF"
	default:
		return StreamRecord{}, fmt.Errorf("%w: %d", ledger.ErrInvalidAction, act.Kind)
	}
	openUs := act.Date.KSTMarketOpenMicros()
	if market == instrument.MarketUS {
		openUs = act.Date.USMarketOpenMicros()
	}
	return StreamRecord{
		Kind:        "corp_action",
		Date:        act.Date,
		EventTs:     timeline.NewEventTs(openUs),
		AvailableTs: timeline.NewAvailableTs(openUs),
		ReceivedTs:  timeline.NewReceivedTs(openUs),
		Symbol:      act.Symbol,
		Market:      mktStr,
		CorpAction: &StreamCorpAction{
			ActionKind:        actionKind,
			Num:               act.Num,
			Den:               act.Den,
			CashPerShare:      act.CashPerShare,
			TaxBps:            act.TaxBps,
			EntitlementSymbol: act.EntitlementSymbol,
		},
	}, nil
}

func fillCanonicalStreamTimestamps(rec StreamRecord) StreamRecord {
	if !rec.Date.IsZero() && rec.EventTs.Micros() == 0 && rec.AvailableTs.Micros() == 0 && rec.ReceivedTs.Micros() == 0 {
		isUS := false
		if rec.Market != "" {
			if mkt, err := ParseMarket(rec.Market); err == nil && mkt == instrument.MarketUS {
				isUS = true
			}
		}
		var us timeline.UtcMicros
		switch rec.Kind {
		case "corp_action":
			if isUS {
				us = rec.Date.USMarketOpenMicros()
			} else {
				us = rec.Date.KSTMarketOpenMicros()
			}
		case "bar":
			if isUS {
				us = rec.Date.USMarketCloseMicros()
			} else {
				us = rec.Date.KSTMarketCloseMicros()
			}
		case "disclosure":
			us = rec.Date.KSTMarketOpenMicros() + eod1800OffsetMicros
			if rec.Disclosure != nil && rec.Disclosure.TimeSource == "" {
				cp := *rec.Disclosure
				cp.TimeSource = opendart.TimeSourceEstimatedEOD1800KST
				rec.Disclosure = &cp
			}
		}
		if us > 0 {
			rec.EventTs = timeline.NewEventTs(us)
			rec.AvailableTs = timeline.NewAvailableTs(us)
			rec.ReceivedTs = timeline.NewReceivedTs(us)
		}
	} else if rec.ReceivedTs.Micros() == 0 && rec.AvailableTs.Micros() > 0 {
		rec.ReceivedTs = timeline.NewReceivedTs(rec.AvailableTs.Micros())
	}
	return rec
}

func WriteStreamJSONL(path string, records []StreamRecord) error {
	sorted := make([]StreamRecord, len(records))
	for i, r := range records {
		sorted[i] = fillCanonicalStreamTimestamps(r)
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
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
	})

	discIdx := pit.NewDisclosureIndex()
	discOwners := make(map[string]streamDiscOwner)
	fundIdx := pit.NewFundamentalIndex()
	seriesIdx := pit.NewSeriesIndex()
	var buf bytes.Buffer
	for i, rec := range sorted {
		if _, err := streamRecordToFact(rec, uint64(i+1), discIdx, discOwners, fundIdx, seriesIdx); err != nil {
			return fmt.Errorf("record %d: %w", i+1, err)
		}
		line, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("record %d: %w", i+1, err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return forward.WriteFileAtomic(path, buf.Bytes(), 0o600)
}

var streamDisclosureParsers = []event.Parser{
	tender.Parser{},
	rights.Parser{},
	buyback.Parser{},
	contract.Parser{},
	ownership.Parser{},
	mezzanine.Parser{},
	governance.Parser{},
}

func validateParsedDisclosureDetail(detail any) error {
	switch doc := detail.(type) {
	case tender.OfferDoc:
		if !doc.IsShareSwap && doc.OfferPrice.IsZero() && doc.TargetShares.IsZero() && doc.StartDate.IsZero() && doc.Condition == tender.ConditionUnknown {
			return fmt.Errorf("malformed tender offer disclosure %s", doc.RceptNo)
		}
		return nil
	case tender.ResultDoc:
		if !doc.WasCancelled && doc.OfferPrice.IsZero() && doc.TargetShares.IsZero() && doc.TenderedShares.IsZero() && doc.BoughtShares.IsZero() {
			return fmt.Errorf("malformed tender result disclosure %s", doc.RceptNo)
		}
		return nil
	case rights.RightsOfferingDoc:
		if !doc.IsWithdrawn && doc.Method == rights.MethodUnknown && doc.NewShares.IsZero() && doc.IssuePrice.IsZero() && doc.RecordDate.IsZero() {
			return fmt.Errorf("malformed rights offering disclosure %s", doc.RceptNo)
		}
		return nil
	case buyback.Doc:
		if doc.Action == "" {
			return fmt.Errorf("malformed buyback disclosure %s", doc.RceptNo)
		}
		return nil
	case contract.Doc:
		if doc.ContractAmountKRW == 0 && !doc.IsTerminated {
			return fmt.Errorf("malformed contract disclosure %s", doc.RceptNo)
		}
		return nil
	case ownership.Doc:
		if doc.Kind == "" {
			return fmt.Errorf("malformed ownership disclosure %s", doc.RceptNo)
		}
		return nil
	case mezzanine.Doc:
		if doc.Bond == "" || doc.Kind == "" {
			return fmt.Errorf("malformed mezzanine disclosure %s", doc.RceptNo)
		}
		return nil
	case governance.Doc:
		if doc.Kind == "" {
			return fmt.Errorf("malformed governance disclosure %s", doc.RceptNo)
		}
		return nil
	default:
		return fmt.Errorf("unexpected parsed disclosure detail %T", detail)
	}
}

type streamDiscOwner struct {
	symbol     string
	family     event.Family
	supersedes string
}

func streamRecordToFact(rec StreamRecord, seq uint64, discIdx *pit.DisclosureIndex, discOwners map[string]streamDiscOwner, fundIdx *pit.FundamentalIndex, seriesIdx *pit.SeriesIndex) (timeline.Fact, error) {
	if rec.Date.IsZero() {
		return timeline.Fact{}, timeline.ErrInvalidDate
	}
	if rec.EventTs.Micros() <= 0 {
		return timeline.Fact{}, timeline.ErrInvalidTimestamp
	}
	if rec.AvailableTs.Micros() < rec.EventTs.Micros() {
		return timeline.Fact{}, timeline.ErrAcausalTimestamp
	}
	if rec.ReceivedTs.Micros() < rec.AvailableTs.Micros() {
		return timeline.Fact{}, fmt.Errorf("received_ts (%d) precedes available_ts (%d)", rec.ReceivedTs.Micros(), rec.AvailableTs.Micros())
	}

	ts := timeline.Timestamps{
		Event:     rec.EventTs,
		Available: rec.AvailableTs,
		Received:  rec.ReceivedTs,
	}

	switch rec.Kind {
	case "bar":
		if rec.Bar == nil || rec.payloadCount() != 1 {
			return timeline.Fact{}, fmt.Errorf("kind \"bar\" requires only bar payload")
		}
		mkt, err := ParseMarket(rec.Market)
		if err != nil {
			return timeline.Fact{}, err
		}
		if instrument.IsKRXExchangeMarket(mkt) {
			if err := opendart.ValidateKRXSymbol(rec.Symbol); err != nil {
				return timeline.Fact{}, err
			}
			minUs := rec.Date.KSTDayStartMicros()
			if rec.EventTs.Micros() < minUs || rec.AvailableTs.Micros() < minUs || timeline.DateFromKSTMicros(rec.EventTs.Micros()) != rec.Date {
				return timeline.Fact{}, fmt.Errorf("bar timestamp (%d/%d) mismatches KST date %s", rec.EventTs.Micros(), rec.AvailableTs.Micros(), rec.Date.ISO())
			}
		} else {
			if err := validateStreamSymbol(rec.Symbol); err != nil {
				return timeline.Fact{}, err
			}
			minUs := rec.Date.USMarketOpenMicros()
			if rec.EventTs.Micros() < minUs || rec.AvailableTs.Micros() < minUs || timeline.DateFromNYMicros(rec.EventTs.Micros()) != rec.Date {
				return timeline.Fact{}, fmt.Errorf("bar timestamp (%d/%d) mismatches US session date %s", rec.EventTs.Micros(), rec.AvailableTs.Micros(), rec.Date.ISO())
			}
		}
		b := rec.Bar
		if !b.IsHalted {
			if b.RawOpen.IsZero() || b.RawHigh.IsZero() || b.RawLow.IsZero() || b.RawClose.IsZero() ||
				b.RawLow.Ticks() > b.RawOpen.Ticks() ||
				b.RawOpen.Ticks() > b.RawHigh.Ticks() ||
				b.RawLow.Ticks() > b.RawClose.Ticks() ||
				b.RawClose.Ticks() > b.RawHigh.Ticks() {
				return timeline.Fact{}, fmt.Errorf("invalid non-halted OHLC bounds for %s on %s", rec.Symbol, rec.Date.ISO())
			}
		} else {
			allZeroOHL := b.RawOpen.IsZero() && b.RawHigh.IsZero() && b.RawLow.IsZero()
			if !allZeroOHL {
				if b.RawOpen.IsZero() || b.RawHigh.IsZero() || b.RawLow.IsZero() || b.RawClose.IsZero() ||
					b.RawLow.Ticks() > b.RawOpen.Ticks() ||
					b.RawOpen.Ticks() > b.RawHigh.Ticks() ||
					b.RawLow.Ticks() > b.RawClose.Ticks() ||
					b.RawClose.Ticks() > b.RawHigh.Ticks() {
					return timeline.Fact{}, fmt.Errorf("invalid halted OHLC bounds for %s on %s", rec.Symbol, rec.Date.ISO())
				}
			}
		}
		return timeline.Fact{
			TS:     ts,
			Seq:    seq,
			Symbol: rec.Symbol,
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date:          rec.Date,
				Symbol:        rec.Symbol,
				Market:        mkt,
				Interval:      b.Interval,
				Session:       b.Session,
				BarStartUs:    b.BarStartUs,
				RawOpen:       b.RawOpen,
				RawHigh:       b.RawHigh,
				RawLow:        b.RawLow,
				RawClose:      b.RawClose,
				PrevClose:     b.PrevClose,
				Volume:        b.Volume,
				IsHalted:      b.IsHalted,
				IsVITriggered: b.IsVITriggered,
				IsDelisted:    b.IsDelisted,
				VerifiedRaw:   b.VerifiedRaw,
			},
		}, nil

	case "disclosure":
		if rec.Disclosure == nil || rec.payloadCount() != 1 {
			return timeline.Fact{}, fmt.Errorf("kind \"disclosure\" requires only disclosure payload")
		}
		if rec.Market != "" {
			if _, err := ParseMarket(rec.Market); err != nil {
				return timeline.Fact{}, err
			}
		}
		if err := opendart.ValidateKRXSymbol(rec.Symbol); err != nil {
			return timeline.Fact{}, err
		}
		d := rec.Disclosure
		if err := opendart.ValidateRceptNo(d.RceptNo); err != nil {
			return timeline.Fact{}, err
		}
		if timeline.DateFromKSTMicros(rec.EventTs.Micros()) != rec.Date {
			return timeline.Fact{}, fmt.Errorf("disclosure %s event_ts (%d) mismatches date %s", d.RceptNo, rec.EventTs.Micros(), rec.Date.ISO())
		}
		if len(d.RceptNo) != 14 || rec.Date.Compact() != d.RceptNo[:8] {
			return timeline.Fact{}, fmt.Errorf("disclosure %s date %s mismatches rcept_no prefix", d.RceptNo, rec.Date.ISO())
		}
		if rec.AvailableTs.Micros() < rec.Date.KSTDayStartMicros() {
			return timeline.Fact{}, fmt.Errorf("disclosure %s available_ts (%d) precedes date %s", d.RceptNo, rec.AvailableTs.Micros(), rec.Date.ISO())
		}
		if d.CorpCode != "" {
			if err := opendart.ValidateCorpCode(d.CorpCode); err != nil {
				return timeline.Fact{}, err
			}
		}
		if d.Supersedes != "" {
			if err := opendart.ValidateRceptNo(d.Supersedes); err != nil {
				return timeline.Fact{}, err
			}
			if d.Supersedes == d.RceptNo {
				return timeline.Fact{}, fmt.Errorf("%w: self-reference %s", pit.ErrSupersedesCycle, d.RceptNo)
			}
			if d.Supersedes > d.RceptNo {
				return timeline.Fact{}, fmt.Errorf("disclosure %s supersedes newer rcept_no %s", d.RceptNo, d.Supersedes)
			}
		}
		if strings.TrimSpace(d.ReportName) == "" {
			return timeline.Fact{}, fmt.Errorf("disclosure %s: empty report_name", d.RceptNo)
		}
		if strings.TrimSpace(d.PlainText) == "" {
			return timeline.Fact{}, fmt.Errorf("disclosure %s: empty plain_text", d.RceptNo)
		}

		var parsed event.ParsedDisclosure
		var matchedParser event.Parser
		for _, p := range streamDisclosureParsers {
			if p.Family() == d.Family {
				matchedParser = p
				break
			}
		}
		if matchedParser == nil {
			return timeline.Fact{}, fmt.Errorf("disclosure %s: unsupported family %q", d.RceptNo, d.Family)
		}
		if !matchedParser.Matches(d.ReportName) {
			return timeline.Fact{}, fmt.Errorf("disclosure %s: report_name %q does not match %s family", d.RceptNo, d.ReportName, d.Family)
		}
		parsed, parseErr := matchedParser.Parse(d.RceptNo, rec.Date.ISO(), rec.Symbol, d.CorpName, d.ReportName, d.PlainText)
		if parseErr != nil {
			return timeline.Fact{}, parseErr
		}
		if err := validateParsedDisclosureDetail(parsed.Detail); err != nil {
			return timeline.Fact{}, err
		}
		effSupersedes := d.Supersedes
		if effSupersedes == "" && parsed.Supersedes != "" {
			if err := opendart.ValidateRceptNo(parsed.Supersedes); err != nil {
				return timeline.Fact{}, err
			}
			if parsed.Supersedes == d.RceptNo {
				return timeline.Fact{}, fmt.Errorf("%w: self-reference %s", pit.ErrSupersedesCycle, d.RceptNo)
			}
			if parsed.Supersedes > d.RceptNo {
				return timeline.Fact{}, fmt.Errorf("disclosure %s supersedes newer rcept_no %s", d.RceptNo, parsed.Supersedes)
			}
			effSupersedes = parsed.Supersedes
		}

		if discOwners != nil {
			if effSupersedes != "" {
				if parent, exists := discOwners[effSupersedes]; exists {
					if parent.symbol != rec.Symbol {
						return timeline.Fact{}, fmt.Errorf("disclosure %s (%s) cannot supersede cross-symbol %s (%s)", d.RceptNo, rec.Symbol, effSupersedes, parent.symbol)
					}
					if parent.family != d.Family {
						return timeline.Fact{}, fmt.Errorf("disclosure %s (%s) cannot supersede cross-family %s (%s)", d.RceptNo, d.Family, effSupersedes, parent.family)
					}
				}
			}
			for childRcept, child := range discOwners {
				if child.supersedes == d.RceptNo {
					if child.symbol != rec.Symbol {
						return timeline.Fact{}, fmt.Errorf("disclosure %s (%s) cannot supersede cross-symbol %s (%s)", childRcept, child.symbol, d.RceptNo, rec.Symbol)
					}
					if child.family != d.Family {
						return timeline.Fact{}, fmt.Errorf("disclosure %s (%s) cannot supersede cross-family %s (%s)", childRcept, child.family, d.RceptNo, d.Family)
					}
				}
			}
		}

		discRec := pit.DisclosureRecord{
			RceptNo:     d.RceptNo,
			Supersedes:  effSupersedes,
			StockCode:   rec.Symbol,
			ReportName:  d.ReportName,
			EventTs:     rec.EventTs,
			AvailableTs: rec.AvailableTs,
			Payload:     parsed.Detail,
		}
		if discIdx != nil {
			if err := discIdx.Add(discRec); err != nil {
				return timeline.Fact{}, err
			}
		}
		if discOwners != nil {
			discOwners[d.RceptNo] = streamDiscOwner{symbol: rec.Symbol, family: d.Family, supersedes: effSupersedes}
		}
		return timeline.Fact{
			TS:      ts,
			Seq:     seq,
			Symbol:  rec.Symbol,
			Kind:    timeline.FactDisclosure,
			Payload: discRec,
		}, nil

	case "corp_action":
		if rec.CorpAction == nil || rec.payloadCount() != 1 {
			return timeline.Fact{}, fmt.Errorf("kind \"corp_action\" requires only corp_action payload")
		}
		var mkt instrument.Market
		if rec.Market != "" {
			var err error
			mkt, err = ParseMarket(rec.Market)
			if err != nil {
				return timeline.Fact{}, err
			}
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
		var actKind ledger.CorpActionKind
		switch ca.ActionKind {
		case "SPLIT":
			if ca.Num <= 0 || ca.Den <= 0 || ca.CashPerShare.Ticks() < 0 || ca.EntitlementSymbol != "" || ca.TaxBps.Int64() != 0 {
				return timeline.Fact{}, fmt.Errorf("%w: invalid SPLIT parameters", ledger.ErrInvalidAction)
			}
			actKind = ledger.CorpSplit
		case "CASH_DIVIDEND":
			if ca.CashPerShare.Ticks() <= 0 || ca.Num != 0 || ca.Den != 0 || ca.EntitlementSymbol != "" || ca.TaxBps.Int64() != 0 {
				return timeline.Fact{}, fmt.Errorf("%w: invalid CASH_DIVIDEND parameters", ledger.ErrInvalidAction)
			}
			actKind = ledger.CorpCashDividend
		case "RIGHTS_ENTITLEMENT":
			if ca.Num <= 0 || ca.Den <= 0 || ca.CashPerShare.Ticks() < 0 || ca.EntitlementSymbol == rec.Symbol || ca.TaxBps.Int64() != 0 {
				return timeline.Fact{}, fmt.Errorf("%w: invalid RIGHTS_ENTITLEMENT parameters", ledger.ErrInvalidAction)
			}
			if err := validateStreamSymbol(ca.EntitlementSymbol); err != nil {
				return timeline.Fact{}, fmt.Errorf("%w: invalid entitlement_symbol %q", ledger.ErrInvalidAction, ca.EntitlementSymbol)
			}
			actKind = ledger.CorpRightsEntitlement
		case "RIGHTS_EXERCISE":
			if ca.Num <= 0 || ca.Den <= 0 || ca.CashPerShare.Ticks() <= 0 || ca.EntitlementSymbol == rec.Symbol || ca.TaxBps.Int64() != 0 {
				return timeline.Fact{}, fmt.Errorf("%w: invalid RIGHTS_EXERCISE parameters", ledger.ErrInvalidAction)
			}
			if err := validateStreamSymbol(ca.EntitlementSymbol); err != nil {
				return timeline.Fact{}, fmt.Errorf("%w: invalid entitlement_symbol %q", ledger.ErrInvalidAction, ca.EntitlementSymbol)
			}
			actKind = ledger.CorpRightsExercise
		case "DELIST":
			if ca.CashPerShare.Ticks() < 0 || ca.Num != 0 || ca.Den != 0 || ca.EntitlementSymbol != "" || ca.TaxBps.Int64() != 0 {
				return timeline.Fact{}, fmt.Errorf("%w: invalid DELIST parameters", ledger.ErrInvalidAction)
			}
			actKind = ledger.CorpDelist
		case "TENDER_PRO_RATA":
			if ca.Num <= 0 || ca.Den <= 0 || ca.Num > ca.Den || ca.CashPerShare.Ticks() <= 0 || ca.EntitlementSymbol != "" || ca.TaxBps.Int64() < 0 || ca.TaxBps.Int64() > fixed.BpsDenom {
				return timeline.Fact{}, fmt.Errorf("%w: invalid TENDER_PRO_RATA parameters", ledger.ErrInvalidAction)
			}
			actKind = ledger.CorpTenderProRata
		case "APPRAISAL_LOCK":
			if ca.Num <= 0 || ca.Den <= 0 || ca.Num > ca.Den || ca.EntitlementSymbol != "" || ca.TaxBps.Int64() != 0 {
				return timeline.Fact{}, fmt.Errorf("%w: invalid APPRAISAL_LOCK parameters", ledger.ErrInvalidAction)
			}
			actKind = ledger.CorpAppraisalLock
		case "APPRAISAL_SETTLE":
			if ca.CashPerShare.Ticks() <= 0 || ca.EntitlementSymbol != "" || ca.TaxBps.Int64() < 0 || ca.TaxBps.Int64() > fixed.BpsDenom || ((ca.Num != 0 || ca.Den != 0) && (ca.Num <= 0 || ca.Den <= 0 || ca.Num > ca.Den)) {
				return timeline.Fact{}, fmt.Errorf("%w: invalid APPRAISAL_SETTLE parameters", ledger.ErrInvalidAction)
			}
			actKind = ledger.CorpAppraisalSettle
		case "SPIN_OFF":
			if ca.Num <= 0 || ca.Den <= 0 || ca.Num >= ca.Den || ca.CashPerShare.Ticks() != 0 || ca.TaxBps.Int64() != 0 || ca.EntitlementSymbol == rec.Symbol {
				return timeline.Fact{}, fmt.Errorf("%w: invalid SPIN_OFF parameters", ledger.ErrInvalidAction)
			}
			if err := validateStreamSymbol(ca.EntitlementSymbol); err != nil {
				return timeline.Fact{}, fmt.Errorf("%w: invalid entitlement_symbol %q", ledger.ErrInvalidAction, ca.EntitlementSymbol)
			}
			actKind = ledger.CorpSpinOff
		default:
			return timeline.Fact{}, fmt.Errorf("%w: unknown action_kind %q", ledger.ErrInvalidAction, ca.ActionKind)
		}
		return timeline.Fact{
			TS:     ts,
			Seq:    seq,
			Symbol: rec.Symbol,
			Kind:   timeline.FactCorpAction,
			Payload: ledger.CorpAction{
				Date:              rec.Date,
				Symbol:            rec.Symbol,
				Market:            mkt,
				Kind:              actKind,
				Num:               ca.Num,
				Den:               ca.Den,
				CashPerShare:      ca.CashPerShare,
				TaxBps:            ca.TaxBps,
				EntitlementSymbol: ca.EntitlementSymbol,
			},
		}, nil

	case "fundamental":
		if rec.Fundamental == nil || rec.payloadCount() != 1 {
			return timeline.Fact{}, fmt.Errorf("kind \"fundamental\" requires only fundamental payload")
		}
		var mkt instrument.Market
		if rec.Market != "" {
			var err error
			mkt, err = ParseMarket(rec.Market)
			if err != nil {
				return timeline.Fact{}, err
			}
		}
		if instrument.IsKRXExchangeMarket(mkt) {
			if err := opendart.ValidateKRXSymbol(rec.Symbol); err != nil {
				return timeline.Fact{}, err
			}
		} else {
			if err := validateStreamSymbol(rec.Symbol); err != nil {
				return timeline.Fact{}, err
			}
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
			Symbol:      rec.Symbol,
			Metric:      sf.Metric,
			PeriodStart: sf.PeriodStart,
			PeriodEnd:   sf.PeriodEnd,
			ReportCode:  sf.ReportCode,
			FilingID:    sf.FilingID,
			Unit:        sf.Unit,
			Value:       sf.Value,
			ScaleExp:    sf.ScaleExp,
			AvailableTs: rec.AvailableTs,
		})
		if err != nil {
			return timeline.Fact{}, err
		}
		if fundIdx != nil {
			if err := fundIdx.Add(normRec); err != nil {
				return timeline.Fact{}, err
			}
		}
		return timeline.Fact{
			TS:      ts,
			Seq:     seq,
			Symbol:  rec.Symbol,
			Kind:    timeline.FactFundamental,
			Payload: normRec,
		}, nil

	case "series":
		if rec.Series == nil || rec.payloadCount() != 1 {
			return timeline.Fact{}, fmt.Errorf("kind \"series\" requires only series payload")
		}
		var mkt instrument.Market
		if rec.Market != "" {
			var err error
			mkt, err = ParseMarket(rec.Market)
			if err != nil {
				return timeline.Fact{}, err
			}
		}
		if rec.Symbol != "" {
			if instrument.IsKRXExchangeMarket(mkt) {
				if err := opendart.ValidateKRXSymbol(rec.Symbol); err != nil {
					return timeline.Fact{}, err
				}
			} else {
				if err := validateStreamSymbol(rec.Symbol); err != nil {
					return timeline.Fact{}, err
				}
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
			Date:        rec.Date,
			Series:      ss.Series,
			Symbol:      rec.Symbol,
			Unit:        ss.Unit,
			Value:       ss.Value,
			ScaleExp:    ss.ScaleExp,
			RevisionID:  ss.RevisionID,
			AvailableTs: rec.AvailableTs,
		})
		if err != nil {
			return timeline.Fact{}, err
		}
		if seriesIdx != nil {
			if err := seriesIdx.Add(normRec); err != nil {
				return timeline.Fact{}, err
			}
		}
		return timeline.Fact{
			TS:      ts,
			Seq:     seq,
			Symbol:  rec.Symbol,
			Kind:    timeline.FactSeries,
			Payload: normRec,
		}, nil

	default:
		return timeline.Fact{}, fmt.Errorf("unknown stream record kind %q", rec.Kind)
	}
}

func readBoundedJSONLLine(br *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		if err == nil {
			if len(buf) == 0 {
				if len(frag) > maxBytes {
					return nil, false, fmt.Errorf("stream line exceeds %d bytes", maxBytes)
				}
				return frag, false, nil
			}
			if len(buf)+len(frag) > maxBytes {
				return nil, false, fmt.Errorf("stream line exceeds %d bytes", maxBytes)
			}
			buf = append(buf, frag...)
			return buf, false, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(buf)+len(frag) > maxBytes {
				return nil, false, fmt.Errorf("stream line exceeds %d bytes", maxBytes)
			}
			buf = append(buf, frag...)
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(buf)+len(frag) > maxBytes {
				return nil, false, fmt.Errorf("stream line exceeds %d bytes", maxBytes)
			}
			if len(buf) == 0 {
				return frag, true, nil
			}
			buf = append(buf, frag...)
			return buf, true, nil
		}
		return nil, false, err
	}
}

func DecodeStreamJSONL(r io.Reader) (*timeline.Stream, string, error) {
	h := sha256.New()
	tee := io.TeeReader(r, h)
	br := bufio.NewReaderSize(tee, 64*1024)

	discIdx := pit.NewDisclosureIndex()
	discOwners := make(map[string]streamDiscOwner)
	fundIdx := pit.NewFundamentalIndex()
	seriesIdx := pit.NewSeriesIndex()
	var facts []timeline.Fact
	lineNo := 0
	for {
		rawLine, atEOF, rErr := readBoundedJSONLLine(br, maxStreamJSONLLineBytes)
		if rErr != nil {
			return nil, "", fmt.Errorf("line %d: %w", lineNo+1, rErr)
		}
		if atEOF && len(rawLine) == 0 {
			break
		}
		lineNo++
		line := bytes.TrimSpace(rawLine)
		if len(line) != 0 {
			dec := json.NewDecoder(bytes.NewReader(line))
			dec.DisallowUnknownFields()
			var rec StreamRecord
			if err := dec.Decode(&rec); err != nil {
				return nil, "", fmt.Errorf("line %d: %w", lineNo, err)
			}
			var trailing any
			if err := dec.Decode(&trailing); err != io.EOF {
				return nil, "", fmt.Errorf("line %d: unexpected trailing JSON data", lineNo)
			}
			fact, err := streamRecordToFact(rec, uint64(len(facts)+1), discIdx, discOwners, fundIdx, seriesIdx)
			if err != nil {
				return nil, "", fmt.Errorf("line %d: %w", lineNo, err)
			}
			facts = append(facts, fact)
		}
		if atEOF {
			break
		}
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		return nil, "", err
	}
	return stream, hex.EncodeToString(h.Sum(nil)), nil
}

func LoadStreamJSONL(path string) (*timeline.Stream, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	return DecodeStreamJSONL(f)
}
