package court

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"

	"parangsae/internal/event"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

func hashUint64(h hash.Hash, v uint64) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	_, _ = h.Write(b[:])
}

func hashInt64(h hash.Hash, v int64) {
	hashUint64(h, uint64(v))
}

func hashBool(h hash.Hash, v bool) {
	if v {
		_, _ = h.Write([]byte{1})
		return
	}
	_, _ = h.Write([]byte{0})
}

func hashStr(h hash.Hash, s string) {
	hashUint64(h, uint64(len(s)))
	_, _ = h.Write([]byte(s))
}

func hashFactPayload(h hash.Hash, payload any) {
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

func hashCorePayload(h hash.Hash, payload any) bool {
	if hashMarketOrCorpPayload(h, payload) {
		return true
	}
	if hashDisclosurePayload(h, payload) {
		return true
	}
	return hashMetricPayload(h, payload)
}

func hashMarketOrCorpPayload(h hash.Hash, payload any) bool {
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

func hashDisclosurePayload(h hash.Hash, payload any) bool {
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

func hashMetricPayload(h hash.Hash, payload any) bool {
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

func hashScalarPayload(h hash.Hash, payload any) bool {
	switch p := payload.(type) {
	case string:
		hashStr(h, "string")
		hashStr(h, p)
	case []byte:
		hashStr(h, "bytes")
		hashUint64(h, uint64(len(p)))
		_, _ = h.Write(p)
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

func hashMarketBar(h hash.Hash, p pit.MarketBar) {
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

func hashCorpAction(h hash.Hash, p ledger.CorpAction) {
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

func hashDisclosureRecord(h hash.Hash, p pit.DisclosureRecord) {
	hashStr(h, "disclosure_record")
	hashStr(h, p.RceptNo)
	hashStr(h, p.Supersedes)
	hashStr(h, p.StockCode)
	hashStr(h, p.ReportName)
	hashInt64(h, int64(p.EventTs.Micros()))
	hashInt64(h, int64(p.AvailableTs.Micros()))
	hashFactPayload(h, p.Payload)
}

func hashParsedDisclosure(h hash.Hash, p event.ParsedDisclosure) {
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

func hashFundamentalRecord(h hash.Hash, p pit.FundamentalRecord) {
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

func hashSeriesRecord(h hash.Hash, p pit.SeriesRecord) {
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
	h := sha256.New()
	hashStr(h, "parangsae:canonical_stream:v2")
	if s == nil || s.Len() == 0 {
		hashUint64(h, 0)
		return hex.EncodeToString(h.Sum(nil))
	}
	hashUint64(h, uint64(s.Len()))
	lastAv, ok := s.LastAvailable()
	if !ok {
		return hex.EncodeToString(h.Sum(nil))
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
	return hex.EncodeToString(h.Sum(nil))
}
