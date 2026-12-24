package streamjsonl

import (
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type Record struct {
	Kind        string               `json:"kind"`
	Date        timeline.Date        `json:"date"`
	EventTs     timeline.EventTs     `json:"event_ts"`
	AvailableTs timeline.AvailableTs `json:"available_ts"`
	ReceivedTs  timeline.ReceivedTs  `json:"received_ts"`
	Symbol      string               `json:"symbol"`
	Market      string               `json:"market,omitempty"`
	Bar         *Bar                 `json:"bar,omitempty"`
	Disclosure  *Disclosure          `json:"disclosure,omitempty"`
	CorpAction  *CorpAction          `json:"corp_action,omitempty"`
	Fundamental *Fundamental         `json:"fundamental,omitempty"`
	Series      *Series              `json:"series,omitempty"`
	TradeTick   *TradeTick           `json:"trade_tick,omitempty"`
	QuoteL1     *QuoteL1             `json:"quote_l1,omitempty"`
	OrderBookL2 *OrderBookL2         `json:"order_book_l2,omitempty"`
}

func (r Record) payloadCount() int {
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

func (r Record) timestamps() timeline.Timestamps {
	return timeline.Timestamps{Event: r.EventTs, Available: r.AvailableTs, Received: r.ReceivedTs}
}

type Bar struct {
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

type Disclosure struct {
	Family     event.Family `json:"family"`
	RceptNo    string       `json:"rcept_no"`
	Supersedes string       `json:"supersedes,omitempty"`
	CorpCode   string       `json:"corp_code,omitempty"`
	CorpName   string       `json:"corp_name,omitempty"`
	ReportName string       `json:"report_name"`
	PlainText  string       `json:"plain_text"`
	TimeSource string       `json:"time_source"`
}

type CorpAction struct {
	ActionKind        string      `json:"action_kind"`
	Num               int64       `json:"num,omitempty"`
	Den               int64       `json:"den,omitempty"`
	CashPerShare      fixed.Price `json:"cash_per_share,omitempty"`
	TaxBps            fixed.Bps   `json:"tax_bps,omitempty"`
	EntitlementSymbol string      `json:"entitlement_symbol,omitempty"`
	Provenance        string      `json:"provenance,omitempty"`
}

type Fundamental struct {
	Metric      string         `json:"metric"`
	PeriodStart timeline.Date  `json:"period_start,omitempty"`
	PeriodEnd   timeline.Date  `json:"period_end"`
	ReportCode  string         `json:"report_code"`
	FilingID    string         `json:"filing_id,omitempty"`
	Unit        pit.MetricUnit `json:"unit"`
	Value       int64          `json:"value"`
	ScaleExp    int8           `json:"scale_exp,omitempty"`
}

type Series struct {
	Series     string         `json:"series"`
	Unit       pit.MetricUnit `json:"unit"`
	Value      int64          `json:"value"`
	ScaleExp   int8           `json:"scale_exp,omitempty"`
	RevisionID string         `json:"revision_id,omitempty"`
}

type TradeTick struct {
	Price         fixed.Price        `json:"price"`
	Qty           fixed.Qty          `json:"qty"`
	AggressorSide string             `json:"aggressor_side,omitempty"`
	TradeID       string             `json:"trade_id,omitempty"`
	TimestampUs   timeline.UtcMicros `json:"timestamp_us,omitempty"`
}

type QuoteL1 struct {
	BidPrice    fixed.Price        `json:"bid_price,omitempty"`
	BidQty      fixed.Qty          `json:"bid_qty,omitempty"`
	AskPrice    fixed.Price        `json:"ask_price,omitempty"`
	AskQty      fixed.Qty          `json:"ask_qty,omitempty"`
	TimestampUs timeline.UtcMicros `json:"timestamp_us,omitempty"`
}

type BookLevel struct {
	Price fixed.Price `json:"price"`
	Qty   fixed.Qty   `json:"qty"`
}

type OrderBookL2 struct {
	IsSnapshot  bool               `json:"is_snapshot"`
	Sequence    uint64             `json:"sequence"`
	Bids        []BookLevel        `json:"bids,omitempty"`
	Asks        []BookLevel        `json:"asks,omitempty"`
	TimestampUs timeline.UtcMicros `json:"timestamp_us,omitempty"`
}
