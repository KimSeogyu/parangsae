package streamjsonl

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrUnsupportedFormat = errors.New("data: unsupported format or payload")

func EncodeStream(stream *timeline.Stream) ([]byte, error) {
	var buf bytes.Buffer
	last, ok := stream.LastAvailable()
	if !ok {
		return nil, nil
	}
	end := timeline.NewDecisionTime(last.Micros())
	cur := stream.Cursor()
	for fact, more := cur.NextAt(end); more; fact, more = cur.NextAt(end) {
		rec, err := recordOfFact(fact.Value())
		if err != nil {
			return nil, err
		}
		line, err := json.Marshal(rec)
		if err != nil {
			return nil, err
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

func recordOfFact(f timeline.Fact) (Record, error) {
	base := Record{EventTs: f.TS.Event, AvailableTs: f.TS.Available, ReceivedTs: f.TS.Received}
	if base.ReceivedTs.Micros() == 0 {
		base.ReceivedTs = timeline.NewReceivedTs(f.TS.Available.Micros())
	}
	switch p := pointedPayload(f.Payload).(type) {
	case pit.MarketBar:
		return barFactRecord(base, p)
	case pit.SeriesRecord:
		return seriesFactRecord(base, p), nil
	case pit.FundamentalRecord:
		return fundamentalFactRecord(base, p), nil
	case ledger.CorpAction:
		return corpActionFactRecord(base, p)
	case pit.TradeTick:
		return tradeTickFactRecord(base, p)
	case pit.QuoteL1:
		return quoteL1FactRecord(base, p)
	case pit.OrderBookL2:
		return orderBookL2FactRecord(base, p)
	case nil:
		return Record{}, fmt.Errorf("%w: nil %T payload", ErrUnsupportedFormat, f.Payload)
	default:
		return Record{}, fmt.Errorf("%w: %T", ErrUnsupportedFormat, f.Payload)
	}
}

func pointedPayload(payload any) any {
	switch p := payload.(type) {
	case *pit.MarketBar:
		return pointed(p)
	case *pit.SeriesRecord:
		return pointed(p)
	case *pit.FundamentalRecord:
		return pointed(p)
	case *ledger.CorpAction:
		return pointed(p)
	case *pit.TradeTick:
		return pointed(p)
	case *pit.QuoteL1:
		return pointed(p)
	case *pit.OrderBookL2:
		return pointed(p)
	default:
		return payload
	}
}

func pointed[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func barFactRecord(base Record, bar pit.MarketBar) (Record, error) {
	market, err := instrument.FormatMarket(bar.Market)
	if err != nil {
		return Record{}, err
	}
	if instrument.IsKRXExchangeMarket(bar.Market) {
		if err := opendart.ValidateKRXSymbol(bar.Symbol); err != nil {
			return Record{}, err
		}
	}
	base.Kind, base.Date, base.Symbol, base.Market = "bar", bar.Date, bar.Symbol, market
	base.Bar = barPayload(bar)
	return base, nil
}

func seriesFactRecord(base Record, sr pit.SeriesRecord) Record {
	base.Kind, base.Date, base.Symbol = "series", sr.Date, sr.Symbol
	base.Series = &Series{Series: sr.Series, Unit: sr.Unit, Value: sr.Value, ScaleExp: sr.ScaleExp, RevisionID: sr.RevisionID}
	return base
}

func fundamentalFactRecord(base Record, fr pit.FundamentalRecord) Record {
	base.Kind, base.Date, base.Symbol = "fundamental", timeline.DateFromKSTMicros(base.AvailableTs.Micros()), fr.Symbol
	base.Fundamental = &Fundamental{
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

func corpActionFactRecord(base Record, act ledger.CorpAction) (Record, error) {
	market, err := optionalMarketName(act.Market)
	if err != nil {
		return Record{}, err
	}
	base.CorpAction, err = corpActionPayload(act)
	if err != nil {
		return Record{}, fmt.Errorf("%w: %w", ErrUnsupportedFormat, err)
	}
	base.Kind, base.Date, base.Symbol, base.Market = "corp_action", act.Date, act.Symbol, market
	return base, nil
}

type bookFact struct {
	kind   string
	symbol string
	market instrument.Market
	stamp  timeline.UtcMicros
}

func bookFactRecord(base Record, f bookFact) (Record, error) {
	market, err := optionalMarketName(f.market)
	if err != nil {
		return Record{}, err
	}
	observed := f.stamp
	if observed <= 0 {
		observed = base.AvailableTs.Micros()
	}
	base.Kind, base.Date, base.Symbol, base.Market = f.kind, instrument.DateAt(observed, f.market), f.symbol, market
	return base, nil
}

func tradeTickFactRecord(base Record, t pit.TradeTick) (Record, error) {
	base.TradeTick = &TradeTick{Price: t.Price, Qty: t.Qty, AggressorSide: t.AggressorSide.String(), TradeID: t.TradeID, TimestampUs: t.TimestampUs}
	return bookFactRecord(base, bookFact{kind: "trade_tick", symbol: t.Symbol, market: t.Market, stamp: t.TimestampUs})
}

func quoteL1FactRecord(base Record, q pit.QuoteL1) (Record, error) {
	base.QuoteL1 = &QuoteL1{BidPrice: q.BidPrice, BidQty: q.BidQty, AskPrice: q.AskPrice, AskQty: q.AskQty, TimestampUs: q.TimestampUs}
	return bookFactRecord(base, bookFact{kind: "quote_l1", symbol: q.Symbol, market: q.Market, stamp: q.TimestampUs})
}

func orderBookL2FactRecord(base Record, ob pit.OrderBookL2) (Record, error) {
	base.OrderBookL2 = &OrderBookL2{
		IsSnapshot:  ob.IsSnapshot,
		Sequence:    ob.Sequence,
		Bids:        encodedLevels(ob.Bids),
		Asks:        encodedLevels(ob.Asks),
		TimestampUs: ob.TimestampUs,
	}
	return bookFactRecord(base, bookFact{kind: "order_book_l2", symbol: ob.Symbol, market: ob.Market, stamp: ob.TimestampUs})
}

func encodedLevels(levels []pit.BookLevel) []BookLevel {
	if len(levels) == 0 {
		return nil
	}
	out := make([]BookLevel, len(levels))
	for i, lv := range levels {
		out[i] = BookLevel{Price: lv.Price, Qty: lv.Qty}
	}
	return out
}
