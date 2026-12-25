package timeline

import (
	"bytes"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type Observation[T any] struct {
	ts    Timestamps
	value T
}

func NewObservation[T any](ts Timestamps, value T) Observation[T] {
	return Observation[T]{ts: ts, value: value}
}

func (o Observation[T]) Timestamps() Timestamps { return o.ts }

type Causal[T any] struct {
	available int64
	value     T
	sealed    bool
}

func (Causal[T]) CausalMarker() {}

func (o Observation[T]) CausalAt(decision DecisionTime) (Causal[T], bool) {
	if o.ts.SourceAvailable > int64(decision.Micros()) {
		return Causal[T]{}, false
	}
	return Causal[T]{available: o.ts.SourceAvailable, value: o.value, sealed: true}, true
}

func SealFact[T any](avail int64, v T) Causal[T] {
	return Causal[T]{available: avail, value: v, sealed: true}
}

func SealDerived[T any](avail int64, v T) Causal[T] {
	return Causal[T]{available: avail, value: v, sealed: true}
}

func (c Causal[T]) Available() AvailableTs {
	if !c.sealed {
		panic("timeline: unsealed Causal value")
	}
	return NewAvailableTs(UtcMicros(c.available))
}

func (c Causal[T]) AvailableTs() int64 {
	if !c.sealed {
		panic("timeline: unsealed Causal value")
	}
	return c.available
}

func (c Causal[T]) Value() T {
	if !c.sealed {
		panic("timeline: unsealed Causal value")
	}
	return c.value
}

func NewBarFact(ts Timestamps, key uint32, p BarPayload) Fact {
	return Fact{TS: ts, InstrumentKey: key, Flags: p.Flags, Kind: FactBar, Slots: [6]fixed.Int128{p.Open, p.High, p.Low, p.Close, p.Volume, p.PrevClose}}
}

func NewTradeTickFact(ts Timestamps, key uint32, p TradeTickPayload) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: FactTradeTick, Slots: [6]fixed.Int128{p.Price, p.Qty, fixed.Int128FromRaw(int64(p.AggressorSide)), uint64ToSlot(p.Sequence)}}
}

func NewQuoteL1Fact(ts Timestamps, key uint32, p QuoteL1Payload) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: FactQuoteL1, Slots: [6]fixed.Int128{p.BidPrice, p.BidQty, p.AskPrice, p.AskQty}}
}

func NewFundingRateFact(ts Timestamps, key uint32, rate, override fixed.Int128) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: FactFundingRate, Slots: [6]fixed.Int128{rate, override}}
}

func NewSettledFundingRateFact(ts Timestamps, key uint32, settled fixed.Int128, meta ControlMeta) Fact {
	return Fact{TS: ts, InstrumentKey: key, Flags: FactFlagFundingSettledOverride, Kind: FactFundingRate, Slots: [6]fixed.Int128{1: settled}, aux: &sparseFact{hasControl: true, control: cloneControlMeta(meta)}}
}

func NewMarkIndexFact(ts Timestamps, key uint32, p MarkIndexPayload) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: FactMarkIndex, Slots: [6]fixed.Int128{p.Mark, p.Index, p.UnderlyingRefClose}}
}

func NewFXRateFact(ts Timestamps, key uint32, rate fixed.Int128) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: FactFXRate, Slots: [6]fixed.Int128{rate}}
}

func NewUniverseStatusFact(ts Timestamps, key uint32, status uint8) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: FactUniverseStatus, Slots: [6]fixed.Int128{fixed.Int128FromRaw(int64(status))}}
}

func NewSeriesFact(ts Timestamps, key uint32, p SeriesPayload) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: FactSeries, Slots: [6]fixed.Int128{p.Value}, aux: &sparseFact{series: p}}
}

func NewBookL2SnapshotFact(ts Timestamps, key uint32, seq uint64, p BookL2Payload) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: FactBookL2Snapshot, Slots: [6]fixed.Int128{uint64ToSlot(seq)}, aux: &sparseFact{bids: cloneBookLevels(p.Bids), asks: cloneBookLevels(p.Asks), bookSeq: seq}}
}

func NewBookL2DeltaFact(ts Timestamps, key uint32, seq uint64, p BookL2Payload) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: FactBookL2Delta, Slots: [6]fixed.Int128{uint64ToSlot(seq)}, aux: &sparseFact{bids: cloneBookLevels(p.Bids), asks: cloneBookLevels(p.Asks), bookSeq: seq}}
}

func NewDisclosureFact(ts Timestamps, key uint32, meta DisclosureMeta, rawJSON []byte) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: FactDisclosure, aux: &sparseFact{disclosureMeta: meta, disclosureJSON: bytes.Clone(rawJSON)}}
}

func NewCorpActionFact(ts Timestamps, key uint32, p CorpActionPayload) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: FactCorpAction, aux: &sparseFact{corpAction: cloneCorpActionPayload(p)}}
}

func NewSettledCorpActionFact(ts Timestamps, key uint32, p CorpActionPayload, meta ControlMeta) Fact {
	return Fact{TS: ts, InstrumentKey: key, Flags: FactFlagCorpActionSettled, Kind: FactCorpAction, aux: &sparseFact{corpAction: cloneCorpActionPayload(p), hasControl: true, control: cloneControlMeta(meta)}}
}

func NewHorizonWatermarkFact(ts Timestamps, clockOffsetUs int64, barrier bool) Fact {
	var flags uint16
	if barrier {
		flags = FactFlagDecisionBarrier
	}
	return Fact{TS: ts, Flags: flags, Kind: FactHorizonWatermark, Slots: [6]fixed.Int128{fixed.Int128FromRaw(clockOffsetUs)}}
}

func NewControlFact(ts Timestamps, kind FactKind, key uint32, meta ControlMeta) Fact {
	return Fact{TS: ts, InstrumentKey: key, Kind: kind, aux: &sparseFact{hasControl: true, control: cloneControlMeta(meta)}}
}

func (f Fact) WithWarmup() Fact {
	f.Flags |= FactFlagWarmup
	return f
}

func validateFactTS(f Fact) error {
	if f.TS.SourceEvent <= 0 || f.TS.SourceAvailable <= 0 {
		return ErrInvalidTimestamp
	}
	if f.TS.SourceAvailable < f.TS.SourceEvent {
		return ErrAcausalTimestamp
	}
	return nil
}

func factLess(a, b Fact) bool {
	if a.TS.SourceAvailable != b.TS.SourceAvailable {
		return a.TS.SourceAvailable < b.TS.SourceAvailable
	}
	if pA, pB := FactKindPriority(a.Kind), FactKindPriority(b.Kind); pA != pB {
		return pA < pB
	}
	if a.TS.SourceEvent != b.TS.SourceEvent {
		return a.TS.SourceEvent < b.TS.SourceEvent
	}
	if a.InstrumentKey != b.InstrumentKey {
		return a.InstrumentKey < b.InstrumentKey
	}
	if dA, dB := FactDiscriminator(a), FactDiscriminator(b); dA != dB {
		return dA < dB
	}
	if a.TS.IngestSeq != b.TS.IngestSeq {
		return a.TS.IngestSeq < b.TS.IngestSeq
	}
	return factTieLess(a, b)
}

func factTieLess(a, b Fact) bool {
	if a.TS.LocalReceived != b.TS.LocalReceived {
		return a.TS.LocalReceived < b.TS.LocalReceived
	}
	if a.Flags != b.Flags {
		return a.Flags < b.Flags
	}
	for i := range a.Slots {
		if c := a.Slots[i].Cmp(b.Slots[i]); c != 0 {
			return c < 0
		}
	}
	return false
}

type Stream struct {
	facts  []Fact
	future []Fact
}

func (s *Stream) at(i int) *Fact {
	if i < len(s.facts) {
		return &s.facts[i]
	}
	return &s.future[i-len(s.facts)]
}

func (s *Stream) firstIndex(match func(*Fact) bool) int {
	return sort.Search(s.Len(), func(i int) bool { return match(s.at(i)) })
}

type StreamCursor struct {
	stream *Stream
	idx    int
}

func NewStream(facts []Fact) (*Stream, error) {
	cp := make([]Fact, len(facts))
	for i, f := range facts {
		if err := validateFactTS(f); err != nil {
			return nil, err
		}
		cp[i] = cloneFact(f)
	}
	sort.SliceStable(cp, func(i, j int) bool {
		return factLess(cp[i], cp[j])
	})
	return &Stream{facts: cp}, nil
}

func (s *Stream) Len() int {
	if s == nil {
		return 0
	}
	return len(s.facts) + len(s.future)
}

func (s *Stream) FirstAvailable() (AvailableTs, bool) {
	if s.Len() == 0 {
		return AvailableTs{}, false
	}
	return NewAvailableTs(UtcMicros(s.at(0).TS.SourceAvailable)), true
}

func (s *Stream) LastAvailable() (AvailableTs, bool) {
	if s.Len() == 0 {
		return AvailableTs{}, false
	}
	return NewAvailableTs(UtcMicros(s.at(s.Len() - 1).TS.SourceAvailable)), true
}

func (s *Stream) Cursor() StreamCursor {
	return StreamCursor{stream: s}
}

func (c *StreamCursor) NextAt(decision DecisionTime) (Causal[Fact], bool) {
	if c.idx >= c.stream.Len() {
		return Causal[Fact]{}, false
	}
	f := *c.stream.at(c.idx)
	if f.TS.SourceAvailable > int64(decision.Micros()) {
		return Causal[Fact]{}, false
	}
	c.idx++
	return SealFact(f.TS.SourceAvailable, cloneFact(f)), true
}

func (s *Stream) CausalSlice(decision DecisionTime) []Causal[Fact] {
	if s.Len() == 0 {
		return nil
	}
	n := s.firstIndex(func(f *Fact) bool { return f.TS.SourceAvailable > int64(decision.Micros()) })
	out := make([]Causal[Fact], n)
	for i := range out {
		f := *s.at(i)
		out[i] = SealFact(f.TS.SourceAvailable, cloneFact(f))
	}
	return out
}

func (s *Stream) startsDecision(i int) bool {
	return i == 0 || s.at(i).TS.SourceAvailable != s.at(i-1).TS.SourceAvailable
}

func (s *Stream) DecisionTimes() []DecisionTime {
	n := 0
	for i := range s.Len() {
		if s.startsDecision(i) {
			n++
		}
	}
	if n == 0 {
		return nil
	}
	out := make([]DecisionTime, 0, n)
	for i := range s.Len() {
		if s.startsDecision(i) {
			out = append(out, NewDecisionTime(UtcMicros(s.at(i).TS.SourceAvailable)))
		}
	}
	return out
}
