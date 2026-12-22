package engine

import (
	"fmt"
	"strings"
	"sync/atomic"

	"parangsae/internal/event"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type HoldoutUnlockToken struct {
	preregSHA256 string
	hypothesisID string
	minted       bool
	consumed     atomic.Bool
}

type HoldoutSession struct {
	preregSHA256 string
	hypothesisID string
	minted       bool
	closed       atomic.Bool
	consumed     atomic.Bool
}

func NewHoldoutUnlockToken(preregSHA256, hypothesisID string) (*HoldoutUnlockToken, error) {
	if strings.TrimSpace(preregSHA256) == "" || strings.TrimSpace(hypothesisID) == "" {
		return nil, ErrHoldoutSealed
	}
	return &HoldoutUnlockToken{
		preregSHA256: preregSHA256,
		hypothesisID: hypothesisID,
		minted:       true,
	}, nil
}

func (t *HoldoutUnlockToken) OpenSession(preregSHA256, hypothesisID string) (*HoldoutSession, error) {
	if t == nil || !t.minted || t.preregSHA256 == "" || t.hypothesisID == "" || strings.TrimSpace(preregSHA256) == "" || strings.TrimSpace(hypothesisID) == "" {
		return nil, ErrHoldoutSealed
	}
	if t.preregSHA256 != preregSHA256 || t.hypothesisID != hypothesisID {
		return nil, ErrHoldoutTokenMismatch
	}
	if !t.consumed.CompareAndSwap(false, true) {
		return nil, ErrHoldoutTokenUsed
	}
	return &HoldoutSession{
		preregSHA256: preregSHA256,
		hypothesisID: hypothesisID,
		minted:       true,
	}, nil
}

func (s *HoldoutSession) Close() {
	if s != nil {
		s.closed.Store(true)
	}
}

func HoldoutCutoff(d timeline.Date) timeline.DecisionTime {
	return timeline.NewDecisionTime(d.KSTDayStartMicros())
}

func FactHoldoutCutoffMicros(isUS bool, cutoffDate timeline.Date) timeline.UtcMicros {
	if isUS {
		return cutoffDate.USMarketOpenMicros()
	}
	return HoldoutCutoff(cutoffDate).Micros()
}

func IsDevFact(f timeline.Fact, cutoffDate timeline.Date) bool {
	if cutoffDate.IsZero() {
		return true
	}
	pDate, hasDate, isUS := FactPayloadDateAndMarket(f)
	if hasDate && !pDate.Before(cutoffDate) {
		return false
	}
	cutUs := FactHoldoutCutoffMicros(isUS, cutoffDate)
	return f.TS.Event.Micros() < cutUs && f.TS.Available.Micros() < cutUs
}

type holdoutBounds struct {
	cutoffDate timeline.Date
	cutUs      timeline.UtcMicros
	minLagDate timeline.Date
	minLagUs   timeline.UtcMicros
}

func checkHoldoutParsedDisclosure(f timeline.Fact, pd event.ParsedDisclosure, b holdoutBounds) (bool, string) {
	if !pd.EventDate.IsZero() && pd.EventDate.Before(b.cutoffDate) {
		return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_event_date=%s < holdout_start=%s", f.Seq, f.Symbol, pd.EventDate.ISO(), b.cutoffDate.ISO())
	}
	if pd.AvailableTs.Micros() > 0 && pd.AvailableTs.Micros() < b.cutUs {
		return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, pd.AvailableTs.Micros(), b.cutUs, b.cutoffDate.ISO())
	}
	return true, ""
}

func checkHoldoutDisclosure(f timeline.Fact, p pit.DisclosureRecord, b holdoutBounds) (bool, string) {
	if p.EventTs.Micros() > 0 && p.EventTs.Micros() < b.cutUs {
		return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_event_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, p.EventTs.Micros(), b.cutUs, b.cutoffDate.ISO())
	}
	if p.AvailableTs.Micros() > 0 && p.AvailableTs.Micros() < b.cutUs {
		return false, fmt.Sprintf("fact seq=%d symbol=%s disclosure_available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, p.AvailableTs.Micros(), b.cutUs, b.cutoffDate.ISO())
	}
	switch pd := p.Payload.(type) {
	case event.ParsedDisclosure:
		return checkHoldoutParsedDisclosure(f, pd, b)
	case *event.ParsedDisclosure:
		if pd != nil {
			return checkHoldoutParsedDisclosure(f, *pd, b)
		}
	}
	return true, ""
}

func checkHoldoutFundamental(f timeline.Fact, p pit.FundamentalRecord, b holdoutBounds) (bool, string) {
	if p.PeriodEnd.IsZero() || p.PeriodEnd.Before(b.minLagDate) {
		return false, fmt.Sprintf("fact seq=%d symbol=%s fundamental period_end=%s precedes holdout lag bound %s", f.Seq, f.Symbol, p.PeriodEnd.ISO(), b.minLagDate.ISO())
	}
	if p.AvailableTs.Micros() < b.cutUs {
		return false, fmt.Sprintf("fact seq=%d symbol=%s fundamental available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, p.AvailableTs.Micros(), b.cutUs, b.cutoffDate.ISO())
	}
	if f.TS.Event.Micros() < b.minLagUs {
		return false, fmt.Sprintf("fact seq=%d symbol=%s fundamental event_ts=%d < lag_cutoff=%d (%s)", f.Seq, f.Symbol, f.TS.Event.Micros(), b.minLagUs, b.minLagDate.ISO())
	}
	return true, ""
}

func checkHoldoutSeries(f timeline.Fact, p pit.SeriesRecord, b holdoutBounds) (bool, string) {
	if p.Date.IsZero() || p.Date.Before(b.minLagDate) {
		return false, fmt.Sprintf("fact seq=%d symbol=%s series date=%s precedes holdout lag bound %s", f.Seq, f.Symbol, p.Date.ISO(), b.minLagDate.ISO())
	}
	if p.AvailableTs.Micros() < b.cutUs {
		return false, fmt.Sprintf("fact seq=%d symbol=%s series available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, p.AvailableTs.Micros(), b.cutUs, b.cutoffDate.ISO())
	}
	if f.TS.Event.Micros() < b.minLagUs {
		return false, fmt.Sprintf("fact seq=%d symbol=%s series event_ts=%d < lag_cutoff=%d (%s)", f.Seq, f.Symbol, f.TS.Event.Micros(), b.minLagUs, b.minLagDate.ISO())
	}
	return true, ""
}

func checkHoldoutPayload(f timeline.Fact, b holdoutBounds) (done, valid bool, reason string) {
	switch p := f.Payload.(type) {
	case pit.DisclosureRecord:
		ok, r := checkHoldoutDisclosure(f, p, b)
		return !ok, ok, r
	case *pit.DisclosureRecord:
		if p == nil {
			return false, true, ""
		}
		ok, r := checkHoldoutDisclosure(f, *p, b)
		return !ok, ok, r
	case event.ParsedDisclosure:
		ok, r := checkHoldoutParsedDisclosure(f, p, b)
		return !ok, ok, r
	case *event.ParsedDisclosure:
		if p == nil {
			return false, true, ""
		}
		ok, r := checkHoldoutParsedDisclosure(f, *p, b)
		return !ok, ok, r
	case pit.FundamentalRecord:
		ok, r := checkHoldoutFundamental(f, p, b)
		return true, ok, r
	case *pit.FundamentalRecord:
		if p == nil {
			return false, true, ""
		}
		ok, r := checkHoldoutFundamental(f, *p, b)
		return true, ok, r
	case pit.SeriesRecord:
		ok, r := checkHoldoutSeries(f, p, b)
		return true, ok, r
	case *pit.SeriesRecord:
		if p == nil {
			return false, true, ""
		}
		ok, r := checkHoldoutSeries(f, *p, b)
		return true, ok, r
	default:
		return false, true, ""
	}
}

func IsValidHoldoutFact(f timeline.Fact, cutoffDate timeline.Date) (bool, string) {
	pDate, hasDate, isUS := FactPayloadDateAndMarket(f)
	if hasDate && pDate.Before(cutoffDate) {
		return false, fmt.Sprintf("fact seq=%d symbol=%s payload_date=%s < holdout_start=%s", f.Seq, f.Symbol, pDate.ISO(), cutoffDate.ISO())
	}
	cutUs := FactHoldoutCutoffMicros(isUS, cutoffDate)
	if f.TS.Available.Micros() < cutUs {
		return false, fmt.Sprintf("fact seq=%d symbol=%s available_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, f.TS.Available.Micros(), cutUs, cutoffDate.ISO())
	}
	minLagDate := cutoffDate.AddDays(-maxHoldoutReportingLagDay)
	b := holdoutBounds{
		cutoffDate: cutoffDate,
		cutUs:      cutUs,
		minLagDate: minLagDate,
		minLagUs:   HoldoutCutoff(minLagDate).Micros(),
	}
	if done, ok, reason := checkHoldoutPayload(f, b); done {
		return ok, reason
	}
	return checkHoldoutKindFallback(f, b)
}

func checkHoldoutKindFallback(f timeline.Fact, b holdoutBounds) (bool, string) {
	if f.Kind == timeline.FactFundamental || f.Kind == timeline.FactSeries {
		if f.TS.Event.Micros() < b.minLagUs {
			return false, fmt.Sprintf("fact seq=%d symbol=%s event_ts=%d < lag_cutoff=%d (%s)", f.Seq, f.Symbol, f.TS.Event.Micros(), b.minLagUs, b.minLagDate.ISO())
		}
		return true, ""
	}
	if f.TS.Event.Micros() < b.cutUs {
		return false, fmt.Sprintf("fact seq=%d symbol=%s event_ts=%d < cutoff=%d (%s)", f.Seq, f.Symbol, f.TS.Event.Micros(), b.cutUs, b.cutoffDate.ISO())
	}
	return true, ""
}

func filterStream(stream *timeline.Stream, cutoffDate timeline.Date, keep func(timeline.Fact) bool) *timeline.Stream {
	if stream == nil {
		s, _ := timeline.NewStream(nil)
		return s
	}
	if stream.Len() == 0 || cutoffDate.IsZero() {
		return stream
	}
	lastAv, ok := stream.LastAvailable()
	if !ok {
		return stream
	}
	endDT := timeline.NewDecisionTime(lastAv.Micros())
	if allStreamFactsMatch(stream, endDT, keep) {
		return stream
	}
	return rebuildFilteredStream(stream, endDT, keep)
}

func allStreamFactsMatch(stream *timeline.Stream, endDT timeline.DecisionTime, keep func(timeline.Fact) bool) bool {
	cur := stream.Cursor()
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			return true
		}
		if !keep(cf.Value()) {
			return false
		}
	}
}

func rebuildFilteredStream(stream *timeline.Stream, endDT timeline.DecisionTime, keep func(timeline.Fact) bool) *timeline.Stream {
	cur := stream.Cursor()
	kept := make([]timeline.Fact, 0, stream.Len())
	for {
		cf, ok := cur.NextAt(endDT)
		if !ok {
			break
		}
		f := cf.Value()
		if keep(f) {
			kept = append(kept, f)
		}
	}
	out, err := timeline.NewStream(kept)
	if err != nil {
		s, _ := timeline.NewStream(nil)
		return s
	}
	return out
}

func FilterDevStream(stream *timeline.Stream, cutoffDate timeline.Date) *timeline.Stream {
	return filterStream(stream, cutoffDate, func(f timeline.Fact) bool {
		return IsDevFact(f, cutoffDate)
	})
}

func FilterHoldoutStream(stream *timeline.Stream, cutoffDate timeline.Date) *timeline.Stream {
	return filterStream(stream, cutoffDate, func(f timeline.Fact) bool {
		valid, _ := IsValidHoldoutFact(f, cutoffDate)
		return valid
	})
}
