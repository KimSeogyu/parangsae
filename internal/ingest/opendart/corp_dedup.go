package opendart

import (
	"sort"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type corpActionSource uint8

const (
	sourceFric corpActionSource = iota + 1
	sourceCr
	sourcePiic
	sourceSplitDoc
)

type dartCorpActionCandidate struct {
	source      corpActionSource
	bddd        timeline.Date
	hasBddd     bool
	preShares   int64
	isAmend     bool
	withdrawn   bool
	blanked     bool
	unsupported error
	event       CorpActionEvent
}

func preSharesCompatible(a, b int64) bool {
	return a == 0 || b == 0 || a == b
}

func withdrawnSupersedesPrev(c, prev dartCorpActionCandidate, distinctBddd bool) bool {
	if distinctBddd {
		return false
	}
	if c.isAmend && c.event.RceptDate.DaysSince(prev.event.RceptDate) <= 365 && preSharesCompatible(c.preShares, prev.preShares) {
		return true
	}
	if !prev.event.EffectiveDate.IsZero() && !c.event.RceptDate.After(prev.event.EffectiveDate) && preSharesCompatible(c.preShares, prev.preShares) {
		return true
	}
	return !prev.event.EffectiveDate.IsZero() && c.preShares > 0 && c.preShares == prev.preShares && c.event.RceptDate.DaysSince(prev.event.EffectiveDate) <= 90
}

func activeSupersedesPrev(c, prev dartCorpActionCandidate, distinctBddd bool) bool {
	if c.isAmend && !distinctBddd && c.event.RceptDate.DaysSince(prev.event.RceptDate) <= 365 && preSharesCompatible(c.preShares, prev.preShares) {
		return true
	}
	if prev.event.EffectiveDate.IsZero() || !c.event.RceptDate.Before(prev.event.EffectiveDate) {
		return false
	}
	if c.hasBddd && !c.bddd.Before(prev.event.EffectiveDate) {
		return false
	}
	if !preSharesCompatible(c.preShares, prev.preShares) {
		return false
	}
	return !distinctBddd || (c.isAmend && !c.withdrawn)
}

func candidateSupersedesPrev(c, prev dartCorpActionCandidate) bool {
	if c.source != prev.source || c.event.Kind != prev.event.Kind {
		return false
	}
	if c.hasBddd && prev.hasBddd && c.bddd == prev.bddd {
		return true
	}
	if !c.event.EffectiveDate.IsZero() && !prev.event.EffectiveDate.IsZero() && c.event.EffectiveDate == prev.event.EffectiveDate {
		return true
	}
	distinctBddd := c.hasBddd && prev.hasBddd
	if prev.withdrawn {
		return false
	}
	if c.withdrawn {
		return withdrawnSupersedesPrev(c, prev, distinctBddd)
	}
	return activeSupersedesPrev(c, prev, distinctBddd)
}

func settlesUnsupported(c, prev dartCorpActionCandidate) bool {
	return (c.isAmend || c.blanked) && preSharesCompatible(c.preShares, prev.preShares)
}

func placeCandidate(slots []dartCorpActionCandidate, c dartCorpActionCandidate) ([]dartCorpActionCandidate, error) {
	last, matches, unsupported := -1, 0, c.unsupported
	for i, s := range slots {
		if !candidateSupersedesPrev(c, s) {
			continue
		}
		last = i
		matches++
		if unsupported == nil {
			unsupported = s.unsupported
		}
	}
	switch {
	case last < 0:
		return append(slots, c), nil
	case unsupported == nil:
		slots[last] = c
	case matches > 1:
		return nil, unsupported
	case settlesUnsupported(c, slots[last]):
		slots[last] = c
	default:
		return append(slots, c), nil
	}
	return slots, nil
}

func collectActiveEventsByEffectiveDate(slots []dartCorpActionCandidate) []CorpActionEvent {
	type effKey struct {
		kind CorpActionKind
		date int
	}
	byEff := make(map[effKey]CorpActionEvent, len(slots))
	for _, s := range slots {
		if s.withdrawn || s.event.EffectiveDate.IsZero() {
			continue
		}
		k := effKey{kind: s.event.Kind, date: s.event.EffectiveDate.Int()}
		if prev, exists := byEff[k]; !exists || s.event.RceptNo > prev.RceptNo {
			byEff[k] = s.event
		}
	}
	out := make([]CorpActionEvent, 0, len(byEff))
	for _, ev := range byEff {
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EffectiveDate.Int() != out[j].EffectiveDate.Int() {
			return out[i].EffectiveDate.Int() < out[j].EffectiveDate.Int()
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].RceptNo < out[j].RceptNo
	})
	return out
}

func dedupCorpActionCandidates(cands []dartCorpActionCandidate) ([]CorpActionEvent, error) {
	work := append([]dartCorpActionCandidate(nil), cands...)
	sort.SliceStable(work, func(i, j int) bool {
		if work[i].event.RceptDate.Int() != work[j].event.RceptDate.Int() {
			return work[i].event.RceptDate.Int() < work[j].event.RceptDate.Int()
		}
		return work[i].event.RceptNo < work[j].event.RceptNo
	})
	slots := make([]dartCorpActionCandidate, 0, len(work))
	for _, c := range work {
		placed, err := placeCandidate(slots, c)
		if err != nil {
			return nil, err
		}
		slots = placed
	}
	for _, s := range slots {
		if s.unsupported != nil {
			return nil, s.unsupported
		}
	}
	return collectActiveEventsByEffectiveDate(slots), nil
}
