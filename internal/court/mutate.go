package court

import (
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func mutateDateValue(d timeline.Date) timeline.Date {
	if d.IsZero() {
		return timeline.MakeDate(2099, time.January, 2)
	}
	return d.AddDays(1)
}

func mutateMarketValue(m instrument.Market) instrument.Market {
	if m == instrument.MarketKRXKOSPI {
		return instrument.MarketKRXKOSDAQ
	}
	return instrument.MarketKRXKOSPI
}

func toggleString(cur, a, b string) string {
	if cur == a {
		return b
	}
	return a
}

func mutateMarketBarValue(p pit.MarketBar) pit.MarketBar {
	mutOHLC, _ := fixed.PriceFromInt(1)
	for cand := int64(1); cand <= 5; cand++ {
		cp, _ := fixed.PriceFromInt(cand)
		if cp != p.RawOpen && cp != p.RawHigh && cp != p.RawLow && cp != p.RawClose {
			mutOHLC = cp
			break
		}
	}
	mutPrev, _ := fixed.PriceFromInt(1)
	if p.PrevClose == mutPrev {
		mutPrev, _ = fixed.PriceFromInt(2)
	}
	mutVol, _ := fixed.QtyFromInt(1)
	if p.Volume == mutVol {
		mutVol, _ = fixed.QtyFromInt(2)
	}
	p.Date = mutateDateValue(p.Date)
	p.Market = mutateMarketValue(p.Market)
	if p.Interval == instrument.Interval5M {
		p.Interval = instrument.Interval15M
	} else {
		p.Interval = instrument.Interval5M
	}
	if p.Session == instrument.SessionNXTPre {
		p.Session = instrument.SessionNXTAfter
	} else {
		p.Session = instrument.SessionNXTPre
	}
	p.BarStartUs += 1_000_000
	p.RawOpen = mutOHLC
	p.RawHigh = mutOHLC
	p.RawLow = mutOHLC
	p.RawClose = mutOHLC
	p.PrevClose = mutPrev
	p.Volume = mutVol
	p.IsHalted = !p.IsHalted
	p.IsVITriggered = !p.IsVITriggered
	p.IsDelisted = !p.IsDelisted
	p.VerifiedRaw = !p.VerifiedRaw
	return p
}

func mutateDisclosureRecordValue(p pit.DisclosureRecord) pit.DisclosureRecord {
	p.ReportName = toggleString(p.ReportName, "MUTATED_FUTURE_DISCLOSURE", "MUTATED_FUTURE_DISCLOSURE_ALT")
	p.Supersedes = ""
	if pd, ok := p.Payload.(event.ParsedDisclosure); ok {
		pd.ReportName = p.ReportName
		pd.Supersedes = ""
		pd.Detail = mutateDisclosureDetail(pd.Detail, "MUTATED_DETAIL")
		p.Payload = pd
		return p
	}
	if pd, ok := p.Payload.(*event.ParsedDisclosure); ok && pd != nil {
		cp := *pd
		cp.ReportName = p.ReportName
		cp.Supersedes = ""
		cp.Detail = mutateDisclosureDetail(cp.Detail, "MUTATED_DETAIL")
		p.Payload = &cp
		return p
	}
	p.Payload = mutateDisclosureDetail(p.Payload, "MUTATED_PAYLOAD")
	return p
}

func mutateParsedDisclosureValue(p event.ParsedDisclosure) event.ParsedDisclosure {
	p.ReportName = toggleString(p.ReportName, "MUTATED_FUTURE_DISCLOSURE", "MUTATED_FUTURE_DISCLOSURE_ALT")
	p.Supersedes = ""
	p.EventDate = mutateDateValue(p.EventDate)
	p.Detail = mutateDisclosureDetail(p.Detail, "MUTATED_DETAIL")
	return p
}

func mutateCorpActionValue(p ledger.CorpAction, fallbackSym string) ledger.CorpAction {
	divPx, _ := fixed.PriceFromInt(1)
	if p.Kind == ledger.CorpCashDividend && p.CashPerShare == divPx {
		divPx, _ = fixed.PriceFromInt(2)
	}
	if p.Symbol == "" {
		p.Symbol = fallbackSym
	}
	p.Date = mutateDateValue(p.Date)
	p.Market = mutateMarketValue(p.Market)
	p.Kind = ledger.CorpCashDividend
	p.CashPerShare = divPx
	p.TaxBps = fixed.NewBps(0)
	p.Num = 1
	p.Den = 1
	p.EntitlementSymbol = ""
	return p
}

func mutateFundamentalRecordValue(p pit.FundamentalRecord) pit.FundamentalRecord {
	if p.Value > 0 {
		p.Value = -2
	} else {
		p.Value = 1
	}
	if p.ScaleExp == 0 {
		p.ScaleExp = -2
	} else {
		p.ScaleExp = 0
	}
	p.ReportCode = toggleString(p.ReportCode, "MUTATED_REPORT", "MUTATED_REPORT_ALT")
	p.FilingID = toggleString(p.FilingID, "MUTATED_FILING", "MUTATED_FILING_ALT")
	p.PeriodStart = mutateDateValue(p.PeriodStart)
	p.PeriodEnd = mutateDateValue(p.PeriodEnd)
	if p.PeriodEnd.Before(p.PeriodStart) {
		p.PeriodEnd = p.PeriodStart
	}
	if p.Unit == pit.UnitKRW {
		p.Unit = pit.UnitUSD
	} else {
		p.Unit = pit.UnitKRW
	}
	return p
}

func mutateSeriesRecordValue(p pit.SeriesRecord) pit.SeriesRecord {
	if p.Value > 0 {
		p.Value = -2
	} else {
		p.Value = 1
	}
	if p.ScaleExp == 0 {
		p.ScaleExp = -2
	} else {
		p.ScaleExp = 0
	}
	p.RevisionID = toggleString(p.RevisionID, "MUTATED_REV", "MUTATED_REV_ALT")
	p.Date = mutateDateValue(p.Date)
	if p.Unit == pit.UnitIndex {
		p.Unit = pit.UnitBps
	} else {
		p.Unit = pit.UnitIndex
	}
	return p
}

func mutateFutureFact(f timeline.Fact) timeline.Fact {
	if next, ok := mutateCoreFactPayload(f.Payload, f.Symbol); ok {
		f.Payload = next
		return f
	}
	if next, ok := mutateBookFactPayload(f.Payload); ok {
		f.Payload = next
		return f
	}
	if next, ok := mutateMetricOrScalarPayload(f.Payload); ok {
		f.Payload = next
	}
	return f
}

func mutateCoreFactPayload(payload any, fallbackSym string) (any, bool) {
	switch p := payload.(type) {
	case pit.MarketBar:
		return mutateMarketBarValue(p), true
	case *pit.MarketBar:
		if p == nil {
			return payload, true
		}
		cp := mutateMarketBarValue(*p)
		return &cp, true
	case pit.DisclosureRecord:
		return mutateDisclosureRecordValue(p), true
	case *pit.DisclosureRecord:
		if p == nil {
			return payload, true
		}
		cp := mutateDisclosureRecordValue(*p)
		return &cp, true
	case event.ParsedDisclosure:
		return mutateParsedDisclosureValue(p), true
	case *event.ParsedDisclosure:
		if p == nil {
			return payload, true
		}
		cp := mutateParsedDisclosureValue(*p)
		return &cp, true
	case ledger.CorpAction:
		return mutateCorpActionValue(p, fallbackSym), true
	case *ledger.CorpAction:
		if p == nil {
			return payload, true
		}
		cp := mutateCorpActionValue(*p, fallbackSym)
		return &cp, true
	default:
		return nil, false
	}
}

func mutateMetricOrScalarPayload(payload any) (any, bool) {
	switch p := payload.(type) {
	case pit.FundamentalRecord:
		return mutateFundamentalRecordValue(p), true
	case *pit.FundamentalRecord:
		if p == nil {
			return payload, true
		}
		cp := mutateFundamentalRecordValue(*p)
		return &cp, true
	case pit.SeriesRecord:
		return mutateSeriesRecordValue(p), true
	case *pit.SeriesRecord:
		if p == nil {
			return payload, true
		}
		cp := mutateSeriesRecordValue(*p)
		return &cp, true
	case string:
		return toggleString(p, "MUTATED_STRING", "MUTATED_STRING_ALT"), true
	case int:
		return p ^ 1, true
	case int64:
		return p ^ 1, true
	case uint64:
		return p ^ 1, true
	case bool:
		return !p, true
	default:
		return nil, false
	}
}
