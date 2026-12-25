package court

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type MutatingFactIterator struct {
	inner         forward.FactIterator
	cutoffAvailUs int64
	err           error
}

func NewMutatingFactIterator(inner forward.FactIterator, cutoffAvailUs int64) *MutatingFactIterator {
	return &MutatingFactIterator{inner: inner, cutoffAvailUs: cutoffAvailUs}
}

func (m *MutatingFactIterator) Next() (timeline.Fact, bool) {
	if m.err != nil || m.inner == nil {
		return timeline.Fact{}, false
	}
	f, ok := m.inner.Next()
	if !ok {
		return timeline.Fact{}, false
	}
	if f.TS.SourceAvailable <= m.cutoffAvailUs {
		return f, true
	}
	mut, err := mutateFutureFact(f)
	if err != nil {
		m.err = err
		return timeline.Fact{}, false
	}
	return mut, true
}

func (m *MutatingFactIterator) Err() error {
	if m.err != nil {
		return m.err
	}
	if m.inner == nil {
		return nil
	}
	return m.inner.Err()
}

func (m *MutatingFactIterator) Close() error {
	if m.inner == nil {
		return nil
	}
	return m.inner.Close()
}

func mutateFutureFact(f timeline.Fact) (timeline.Fact, error) {
	switch f.Kind {
	case timeline.FactBar:
		return mutateBarFact(f), nil
	case timeline.FactTradeTick:
		return mutateTradeTickFact(f), nil
	case timeline.FactQuoteL1:
		return mutateQuoteL1Fact(f), nil
	case timeline.FactBookL2Snapshot, timeline.FactBookL2Delta:
		return mutateBookL2Fact(f), nil
	case timeline.FactDisclosure:
		return mutateDisclosureFact(f)
	case timeline.FactCorpAction:
		return mutateCorpActionFact(f), nil
	case timeline.FactSeries:
		return mutateSeriesFact(f), nil
	case timeline.FactFundingRate:
		return mutateFundingRateFact(f), nil
	case timeline.FactMarkIndex:
		return mutateMarkIndexFact(f), nil
	case timeline.FactFXRate:
		return mutateFXRateFact(f), nil
	case timeline.FactUniverseStatus:
		return mutateUniverseStatusFact(f), nil
	default:
		return f, nil
	}
}

func mutateBarFact(f timeline.Fact) timeline.Fact {
	p, ok := f.Bar()
	if !ok {
		return f
	}
	mutOHLC := distinctFixedInt128(p.Open, p.High, p.Low, p.Close)
	mutPrev := distinctBookQty(p.PrevClose)
	mutVol := distinctBookQty(p.Volume)
	p.Open = mutOHLC
	p.High = mutOHLC
	p.Low = mutOHLC
	p.Close = mutOHLC
	p.PrevClose = mutPrev
	p.Volume = mutVol
	p.Flags ^= timeline.FactFlagBarHalted | timeline.FactFlagBarDelisted | timeline.FactFlagBarVITriggered | timeline.FactFlagBarVerifiedRaw
	if p.Flags&timeline.FactFlagBarSessionNXTPre != 0 {
		p.Flags &^= timeline.FactFlagBarSessionNXTPre
		p.Flags |= timeline.FactFlagBarSessionNXTAfter
	} else {
		p.Flags &^= timeline.FactFlagBarSessionNXTAfter
		p.Flags |= timeline.FactFlagBarSessionNXTPre
	}
	return timeline.NewBarFact(f.TS, f.InstrumentKey, p)
}

func mutateCorpActionFact(f timeline.Fact) timeline.Fact {
	p, ok := f.CorpActionData()
	if !ok {
		return f
	}
	one, _ := fixed.Int128FromInt(1)
	two, _ := fixed.Int128FromInt(2)
	divPx := one
	if p.Kind == timeline.CorpActionCashDividend && p.CashPerShare.Cmp(one) == 0 {
		divPx = two
	}
	p.Kind = timeline.CorpActionCashDividend
	p.CashPerShare = divPx
	p.TaxBps = fixed.BpsZero
	p.Num = 0
	p.Den = 0
	p.EntitlementInstrumentID = ""
	p.Override = nil
	return timeline.NewCorpActionFact(f.TS, f.InstrumentKey, p)
}

func mutateSeriesFact(f timeline.Fact) timeline.Fact {
	p, ok := f.SeriesMeta()
	if !ok {
		return f
	}
	one, _ := fixed.Int128FromInt(1)
	negTenPct, _ := p.Value.MulDivFloor(fixed.Int128FromRaw(9_000), fixed.Int128FromRaw(fixed.BpsDenom))
	if p.Value.IsZero() {
		p.Value = one
	} else if negTenPct.Cmp(p.Value) == 0 {
		p.Value, _ = p.Value.Neg()
	} else {
		p.Value = negTenPct
	}
	p.Date = mutateDateValue(p.Date)
	if p.RevisionID == "MUTATED_REV" {
		p.RevisionID = "MUTATED_REV_ALT"
	} else {
		p.RevisionID = "MUTATED_REV"
	}
	return timeline.NewSeriesFact(f.TS, f.InstrumentKey, p)
}

func mutateFundingRateFact(f timeline.Fact) timeline.Fact {
	rate, override, ok := f.FundingRate()
	if !ok {
		return f
	}
	if rate.IsZero() {
		rate = fixed.Int128FromRaw(100_000_000)
	} else {
		neg, _ := rate.Neg()
		scaled, err := neg.MulDivFloor(fixed.Int128FromRaw(15_000), fixed.Int128FromRaw(fixed.BpsDenom))
		if err == nil && !scaled.IsZero() {
			rate = scaled
		} else {
			rate = neg
		}
	}
	if f.Flags&timeline.FactFlagFundingSettledOverride != 0 {
		if !override.IsZero() {
			override, _ = override.Neg()
		} else {
			override = fixed.ScaleInt128
		}
		meta, _ := f.ControlMeta()
		return timeline.NewSettledFundingRateFact(f.TS, f.InstrumentKey, override, meta)
	}
	return timeline.NewFundingRateFact(f.TS, f.InstrumentKey, rate, override)
}

func shockTenPct(v fixed.Int128) fixed.Int128 {
	if v.IsZero() {
		return fixed.ScaleInt128
	}
	up, err := v.MulDivFloor(fixed.Int128FromRaw(11_000), fixed.Int128FromRaw(fixed.BpsDenom))
	if err == nil && up.Cmp(v) != 0 {
		return up
	}
	next, _ := v.Add(fixed.ScaleInt128)
	return next
}

func mutateMarkIndexFact(f timeline.Fact) timeline.Fact {
	p, ok := f.MarkIndex()
	if !ok {
		return f
	}
	p.Mark = shockTenPct(p.Mark)
	p.Index = shockTenPct(p.Index)
	if !p.UnderlyingRefClose.IsZero() {
		p.UnderlyingRefClose = shockTenPct(p.UnderlyingRefClose)
	}
	return timeline.NewMarkIndexFact(f.TS, f.InstrumentKey, p)
}

func mutateFXRateFact(f timeline.Fact) timeline.Fact {
	rate, ok := f.FXRate()
	if !ok {
		return f
	}
	if rate.IsZero() {
		rate = fixed.ScaleInt128
	} else {
		up, err := rate.MulDivFloor(fixed.Int128FromRaw(10_500), fixed.Int128FromRaw(fixed.BpsDenom))
		if err == nil && up.Cmp(rate) != 0 {
			rate = up
		} else {
			rate, _ = rate.Add(fixed.ScaleInt128)
		}
	}
	return timeline.NewFXRateFact(f.TS, f.InstrumentKey, rate)
}

func mutateUniverseStatusFact(f timeline.Fact) timeline.Fact {
	st, ok := f.UniverseStatus()
	if !ok {
		return f
	}
	if st == timeline.UniverseListed {
		return timeline.NewUniverseStatusFact(f.TS, f.InstrumentKey, timeline.UniverseHalted)
	}
	return timeline.NewUniverseStatusFact(f.TS, f.InstrumentKey, timeline.UniverseListed)
}
