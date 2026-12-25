package timeline

import (
	"bytes"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type HorizonWatermark struct {
	availUs int64
}

func (w *HorizonWatermark) Advance(availUs int64) int64 {
	if availUs > w.availUs {
		w.availUs = availUs
	}
	return w.availUs
}

func (w HorizonWatermark) Current() int64 {
	return w.availUs
}

func AdvanceHorizonWatermark(prevUs, availUs int64) int64 {
	if availUs > prevUs {
		return availUs
	}
	return prevUs
}

func (s *Stream) cloneRange(from, to int) *Stream {
	cp := make([]Fact, to-from)
	for i := range cp {
		cp[i] = cloneFact(*s.at(from + i))
	}
	return &Stream{facts: cp}
}

func (s *Stream) FilterBefore(cutoff DecisionTime) *Stream {
	if s.Len() == 0 {
		return &Stream{}
	}
	return s.cloneRange(0, s.firstIndex(func(f *Fact) bool { return f.TS.SourceAvailable >= int64(cutoff.Micros()) }))
}

func (s *Stream) FilterFrom(start DecisionTime) *Stream {
	if s.Len() == 0 {
		return &Stream{}
	}
	return s.cloneRange(s.firstIndex(func(f *Fact) bool { return f.TS.SourceAvailable >= int64(start.Micros()) }), s.Len())
}

type FutureMutation struct {
	base         *Stream
	mutated      []Fact
	lastDisorder int
}

func (s *Stream) MutateFuture(mutate func(Fact) Fact) *FutureMutation {
	m := &FutureMutation{base: s, mutated: make([]Fact, s.Len())}
	for i := range m.mutated {
		m.mutated[i] = cloneFact(mutate(cloneFact(*s.at(i))))
		if i > 0 && factLess(m.mutated[i], m.mutated[i-1]) {
			m.lastDisorder = i
		}
	}
	return m
}

func (m *FutureMutation) After(cutoff DecisionTime) (*Stream, error) {
	split := m.base.firstIndex(func(f *Fact) bool { return f.TS.SourceAvailable > int64(cutoff.Micros()) })
	future := m.mutated[split:]
	for i := range future {
		if err := validateFactTS(future[i]); err != nil {
			return nil, err
		}
		if future[i].TS.SourceAvailable <= int64(cutoff.Micros()) {
			return nil, ErrInvalidMutation
		}
	}
	if m.lastDisorder > split {
		future = append([]Fact(nil), future...)
		sort.SliceStable(future, func(i, j int) bool { return factLess(future[i], future[j]) })
	}
	return &Stream{facts: m.base.prefix(split), future: future}, nil
}

func (s *Stream) prefix(n int) []Fact {
	if n == 0 {
		return nil
	}
	if n <= len(s.facts) {
		return s.facts[:n:n]
	}
	out := make([]Fact, n)
	for i := range out {
		out[i] = *s.at(i)
	}
	return out
}

func (f Fact) Bar() (BarPayload, bool) {
	if f.Kind != FactBar {
		return BarPayload{}, false
	}
	return BarPayload{
		Open:      f.Slots[0],
		High:      f.Slots[1],
		Low:       f.Slots[2],
		Close:     f.Slots[3],
		Volume:    f.Slots[4],
		PrevClose: f.Slots[5],
		Flags:     f.Flags,
	}, true
}

func (f Fact) TradeTick() (TradeTickPayload, bool) {
	if f.Kind != FactTradeTick {
		return TradeTickPayload{}, false
	}
	side, _ := f.Slots[2].RawToInt64()
	return TradeTickPayload{
		Price:         f.Slots[0],
		Qty:           f.Slots[1],
		AggressorSide: uint8(side),
		Sequence:      slotToUint64(f.Slots[3]),
	}, true
}

func (f Fact) QuoteL1() (QuoteL1Payload, bool) {
	if f.Kind != FactQuoteL1 {
		return QuoteL1Payload{}, false
	}
	return QuoteL1Payload{
		BidPrice: f.Slots[0],
		BidQty:   f.Slots[1],
		AskPrice: f.Slots[2],
		AskQty:   f.Slots[3],
	}, true
}

func (f Fact) FundingRate() (fixed.Int128, fixed.Int128, bool) {
	if f.Kind != FactFundingRate {
		return fixed.Int128{}, fixed.Int128{}, false
	}
	return f.Slots[0], f.Slots[1], true
}

func (f Fact) MarkIndex() (MarkIndexPayload, bool) {
	if f.Kind != FactMarkIndex {
		return MarkIndexPayload{}, false
	}
	return MarkIndexPayload{
		Mark:               f.Slots[0],
		Index:              f.Slots[1],
		UnderlyingRefClose: f.Slots[2],
	}, true
}

func (f Fact) FXRate() (fixed.Int128, bool) {
	if f.Kind != FactFXRate {
		return fixed.Int128{}, false
	}
	return f.Slots[0], true
}

func (f Fact) UniverseStatus() (uint8, bool) {
	if f.Kind != FactUniverseStatus {
		return 0, false
	}
	v, _ := f.Slots[0].RawToInt64()
	return uint8(v), true
}

func (f Fact) ClockOffsetUs() (int64, bool) {
	if f.Kind != FactHorizonWatermark {
		return 0, false
	}
	v, err := f.Slots[0].RawToInt64()
	if err != nil {
		return 0, false
	}
	return v, true
}

func (f Fact) SeriesMeta() (SeriesPayload, bool) {
	if f.Kind != FactSeries || f.aux == nil {
		return SeriesPayload{}, false
	}
	return f.aux.series, true
}

func (f Fact) BookL2() (BookL2Payload, bool) {
	if (f.Kind != FactBookL2Snapshot && f.Kind != FactBookL2Delta) || f.aux == nil {
		return BookL2Payload{}, false
	}
	return BookL2Payload{
		Bids: cloneBookLevels(f.aux.bids),
		Asks: cloneBookLevels(f.aux.asks),
	}, true
}

func (f Fact) BidCount() int {
	if f.aux == nil {
		return 0
	}
	return len(f.aux.bids)
}

func (f Fact) BidAt(i int) BookLevel {
	if f.aux == nil || i < 0 || i >= len(f.aux.bids) {
		return BookLevel{}
	}
	return f.aux.bids[i]
}

func (f Fact) AskCount() int {
	if f.aux == nil {
		return 0
	}
	return len(f.aux.asks)
}

func (f Fact) AskAt(i int) BookLevel {
	if f.aux == nil || i < 0 || i >= len(f.aux.asks) {
		return BookLevel{}
	}
	return f.aux.asks[i]
}

func (f Fact) BookSequence() uint64 {
	if f.aux == nil {
		return 0
	}
	return f.aux.bookSeq
}

func (f Fact) CopyLevels(dstBids, dstAsks []BookLevel) ([]BookLevel, []BookLevel) {
	if f.aux == nil {
		return dstBids[:0], dstAsks[:0]
	}
	return append(dstBids[:0], f.aux.bids...), append(dstAsks[:0], f.aux.asks...)
}

func (f Fact) DisclosureMeta() (DisclosureMeta, bool) {
	if f.Kind != FactDisclosure || f.aux == nil {
		return DisclosureMeta{}, false
	}
	return f.aux.disclosureMeta, true
}

func (f Fact) DisclosureJSON() ([]byte, bool) {
	if f.Kind != FactDisclosure || f.aux == nil {
		return nil, false
	}
	return bytes.Clone(f.aux.disclosureJSON), true
}

func (f Fact) CorpActionData() (CorpActionPayload, bool) {
	if f.Kind != FactCorpAction || f.aux == nil {
		return CorpActionPayload{}, false
	}
	return cloneCorpActionPayload(f.aux.corpAction), true
}

func (f Fact) CorpActionOverride() *CorpActionAllocationOverride {
	if f.Kind != FactCorpAction || f.aux == nil || f.aux.corpAction.Override == nil {
		return nil
	}
	return cloneCorpActionOverride(f.aux.corpAction.Override)
}

func (f Fact) ControlMeta() (ControlMeta, bool) {
	if f.aux == nil || !f.aux.hasControl {
		return ControlMeta{}, false
	}
	return cloneControlMeta(f.aux.control), true
}

func (f Fact) ControlJSON() ([]byte, bool) {
	if f.aux == nil || !f.aux.hasControl {
		return nil, false
	}
	return bytes.Clone(f.aux.control.RawJSON), true
}
