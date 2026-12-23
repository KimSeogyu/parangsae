package court

import (
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func hashFactPayload(h *streamHasher, payload any) {
	if payload == nil {
		hashStr(h, "nil")
		return
	}
	if hashCorePayload(h, payload) {
		return
	}
	if hashEventDocPayload(h, payload) {
		return
	}
	if hashScalarPayload(h, payload) {
		return
	}
	hashStr(h, "other")
	hashStr(h, fmt.Sprintf("%T", payload))
	if b, err := json.Marshal(payload); err == nil {
		hashStr(h, string(b))
	}
	hashStr(h, fmt.Sprintf("%#v", payload))
}

func hashCorePayload(h *streamHasher, payload any) bool {
	if hashMarketOrCorpPayload(h, payload) {
		return true
	}
	if hashBookPayload(h, payload) {
		return true
	}
	if hashDisclosurePayload(h, payload) {
		return true
	}
	return hashMetricPayload(h, payload)
}

func hashMarketOrCorpPayload(h *streamHasher, payload any) bool {
	switch p := payload.(type) {
	case pit.MarketBar:
		hashMarketBar(h, p)
	case *pit.MarketBar:
		if p == nil {
			hashStr(h, "nil_bar")
			return true
		}
		hashMarketBar(h, *p)
	case ledger.CorpAction:
		hashCorpAction(h, p)
	case *ledger.CorpAction:
		if p == nil {
			hashStr(h, "nil_corp_action")
			return true
		}
		hashCorpAction(h, *p)
	default:
		return false
	}
	return true
}

func hashDisclosurePayload(h *streamHasher, payload any) bool {
	switch p := payload.(type) {
	case pit.DisclosureRecord:
		hashDisclosureRecord(h, p)
	case *pit.DisclosureRecord:
		if p == nil {
			hashStr(h, "nil_disclosure_record")
			return true
		}
		hashDisclosureRecord(h, *p)
	case event.ParsedDisclosure:
		hashParsedDisclosure(h, p)
	case *event.ParsedDisclosure:
		if p == nil {
			hashStr(h, "nil_parsed_disclosure")
			return true
		}
		hashParsedDisclosure(h, *p)
	default:
		return false
	}
	return true
}

func hashMetricPayload(h *streamHasher, payload any) bool {
	switch p := payload.(type) {
	case pit.FundamentalRecord:
		hashFundamentalRecord(h, p)
	case *pit.FundamentalRecord:
		if p == nil {
			hashStr(h, "nil_fundamental_record")
			return true
		}
		hashFundamentalRecord(h, *p)
	case pit.SeriesRecord:
		hashSeriesRecord(h, p)
	case *pit.SeriesRecord:
		if p == nil {
			hashStr(h, "nil_series_record")
			return true
		}
		hashSeriesRecord(h, *p)
	default:
		return false
	}
	return true
}

func hashScalarPayload(h *streamHasher, payload any) bool {
	switch p := payload.(type) {
	case string:
		hashStr(h, "string")
		hashStr(h, p)
	case []byte:
		hashStr(h, "bytes")
		hashStr(h, string(p))
	case int:
		hashStr(h, "int")
		hashInt64(h, int64(p))
	case int64:
		hashStr(h, "int64")
		hashInt64(h, p)
	case uint64:
		hashStr(h, "uint64")
		hashUint64(h, p)
	case bool:
		hashStr(h, "bool")
		hashBool(h, p)
	default:
		return false
	}
	return true
}

func hashMarketBar(h *streamHasher, p pit.MarketBar) {
	hashStr(h, "bar")
	hashStr(h, p.Date.ISO())
	hashStr(h, p.Symbol)
	hashInt64(h, int64(p.Market))
	hashInt64(h, p.RawOpen.Ticks())
	hashInt64(h, p.RawHigh.Ticks())
	hashInt64(h, p.RawLow.Ticks())
	hashInt64(h, p.RawClose.Ticks())
	hashInt64(h, p.PrevClose.Ticks())
	hashInt64(h, p.Volume.Ticks())
	hashBool(h, p.IsHalted)
	hashBool(h, p.IsDelisted)
	hashBool(h, p.VerifiedRaw)
	hashInt64(h, int64(p.Interval))
	hashInt64(h, int64(p.Session))
	hashInt64(h, int64(p.BarStartUs))
	hashBool(h, p.IsVITriggered)
}

func hashCorpAction(h *streamHasher, p ledger.CorpAction) {
	hashStr(h, "corp_action")
	hashStr(h, p.Date.ISO())
	hashStr(h, p.Symbol)
	hashInt64(h, int64(p.Kind))
	hashInt64(h, p.Num)
	hashInt64(h, p.Den)
	hashInt64(h, p.CashPerShare.Ticks())
	hashStr(h, p.EntitlementSymbol)
	hashInt64(h, int64(p.Market))
	hashInt64(h, p.TaxBps.Int64())
}

func hashDisclosureRecord(h *streamHasher, p pit.DisclosureRecord) {
	hashStr(h, "disclosure_record")
	hashStr(h, p.RceptNo)
	hashStr(h, p.Supersedes)
	hashStr(h, p.StockCode)
	hashStr(h, p.ReportName)
	hashInt64(h, int64(p.EventTs.Micros()))
	hashInt64(h, int64(p.AvailableTs.Micros()))
	hashFactPayload(h, p.Payload)
}

func hashParsedDisclosure(h *streamHasher, p event.ParsedDisclosure) {
	hashStr(h, "parsed_disclosure")
	hashStr(h, string(p.Family))
	hashStr(h, p.RceptNo)
	hashStr(h, p.Supersedes)
	hashStr(h, p.StockCode)
	hashStr(h, p.ReportName)
	hashStr(h, p.EventDate.ISO())
	hashInt64(h, int64(p.AvailableTs.Micros()))
	hashStr(h, p.Unread)
	hashFactPayload(h, p.Detail)
}

func hashFundamentalRecord(h *streamHasher, p pit.FundamentalRecord) {
	hashStr(h, "fundamental_record")
	hashStr(h, p.Symbol)
	hashStr(h, p.Metric)
	hashStr(h, p.PeriodStart.ISO())
	hashStr(h, p.PeriodEnd.ISO())
	hashStr(h, p.ReportCode)
	hashStr(h, p.FilingID)
	hashStr(h, string(p.Unit))
	val, exp := p.Value, p.ScaleExp
	if cv, ce, err := pit.CanonicalMetricValue(p.Value, p.ScaleExp); err == nil {
		val, exp = cv, ce
	}
	hashInt64(h, val)
	hashInt64(h, int64(exp))
	hashInt64(h, int64(p.AvailableTs.Micros()))
}

func hashSeriesRecord(h *streamHasher, p pit.SeriesRecord) {
	hashStr(h, "series_record")
	hashStr(h, p.Date.ISO())
	hashStr(h, p.Series)
	hashStr(h, p.Symbol)
	hashStr(h, string(p.Unit))
	val, exp := p.Value, p.ScaleExp
	if cv, ce, err := pit.CanonicalMetricValue(p.Value, p.ScaleExp); err == nil {
		val, exp = cv, ce
	}
	hashInt64(h, val)
	hashInt64(h, int64(exp))
	hashStr(h, p.RevisionID)
	hashInt64(h, int64(p.AvailableTs.Micros()))
}

func canonicalStreamSHA256(s *timeline.Stream) string {
	h := newStreamHasher()
	hashStr(h, "parangsae:canonical_stream:v2")
	if s == nil || s.Len() == 0 {
		hashUint64(h, 0)
		return h.digest()
	}
	hashUint64(h, uint64(s.Len()))
	lastAv, ok := s.LastAvailable()
	if !ok {
		return h.digest()
	}
	cur := s.Cursor()
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	for {
		cf, hasNext := cur.NextAt(endDT)
		if !hasNext {
			break
		}
		f := cf.Value()
		hashUint64(h, uint64(f.Kind))
		hashStr(h, f.Symbol)
		hashInt64(h, int64(f.TS.Event.Micros()))
		hashInt64(h, int64(f.TS.Available.Micros()))
		hashFactPayload(h, f.Payload)
	}
	return h.digest()
}
