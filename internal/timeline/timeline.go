package timeline

import (
	"fmt"
	"sort"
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
	available AvailableTs
	value     T
	sealed    bool
	mutable   bool
}

func (o Observation[T]) CausalAt(decision DecisionTime) (Causal[T], bool) {
	if o.ts.Available.Micros() > decision.Micros() {
		return Causal[T]{}, false
	}
	mut := isMutablePayload(o.value)
	val := o.value
	if mut {
		if cloned, ok := clonePayload(o.value).(T); ok {
			val = cloned
		}
	}
	return Causal[T]{
		available: o.ts.Available,
		value:     val,
		sealed:    true,
		mutable:   mut,
	}, true
}

func (c Causal[T]) Available() AvailableTs {
	if !c.sealed {
		panic("timeline: unsealed Causal value")
	}
	return c.available
}

func (c Causal[T]) Value() T {
	if !c.sealed {
		panic("timeline: unsealed Causal value")
	}
	if !c.mutable {
		return c.value
	}
	if cloned, ok := clonePayload(c.value).(T); ok {
		return cloned
	}
	return c.value
}

type FactKind uint8

const (
	FactBar FactKind = iota + 1
	FactDisclosure
	FactCorpAction
	FactOrderUpdate
	FactSettlement
	FactRiskHalt
	FactFundamental
	FactSeries
	FactTradeTick
	FactQuoteL1
	FactOrderBookL2
)

type Fact struct {
	TS      Timestamps
	Seq     uint64
	Symbol  string
	Kind    FactKind
	Payload any
}

func validateFactTS(f Fact) error {
	if f.TS.Event.Micros() <= 0 || f.TS.Available.Micros() <= 0 {
		return ErrInvalidTimestamp
	}
	if f.TS.Available.Micros() < f.TS.Event.Micros() {
		return ErrAcausalTimestamp
	}
	return nil
}

func factLess(a, b Fact) bool {
	if a.TS.Available.Micros() != b.TS.Available.Micros() {
		return a.TS.Available.Micros() < b.TS.Available.Micros()
	}
	if a.TS.Event.Micros() != b.TS.Event.Micros() {
		return a.TS.Event.Micros() < b.TS.Event.Micros()
	}
	if a.Seq != b.Seq {
		return a.Seq < b.Seq
	}
	if a.Kind != b.Kind {
		return a.Kind < b.Kind
	}
	if a.Symbol != b.Symbol {
		return a.Symbol < b.Symbol
	}
	if a.TS.Received.Micros() != b.TS.Received.Micros() {
		return a.TS.Received.Micros() < b.TS.Received.Micros()
	}
	return fmt.Sprintf("%T:%#v", a.Payload, a.Payload) < fmt.Sprintf("%T:%#v", b.Payload, b.Payload)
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
	return s.at(0).TS.Available, true
}

func (s *Stream) LastAvailable() (AvailableTs, bool) {
	if s.Len() == 0 {
		return AvailableTs{}, false
	}
	return s.at(s.Len() - 1).TS.Available, true
}

func (s *Stream) Cursor() StreamCursor {
	return StreamCursor{stream: s}
}

func (c *StreamCursor) NextAt(decision DecisionTime) (Causal[Fact], bool) {
	if c.idx >= c.stream.Len() {
		return Causal[Fact]{}, false
	}
	f := *c.stream.at(c.idx)
	if f.TS.Available.Micros() > decision.Micros() {
		return Causal[Fact]{}, false
	}
	c.idx++
	mut := isMutablePayload(f.Payload)
	if mut {
		f.Payload = clonePayload(f.Payload)
	}
	return Causal[Fact]{
		available: f.TS.Available,
		value:     f,
		sealed:    true,
		mutable:   mut,
	}, true
}

func (s *Stream) CausalSlice(decision DecisionTime) []Causal[Fact] {
	if s.Len() == 0 {
		return nil
	}
	n := s.firstIndex(func(f *Fact) bool { return f.TS.Available.Micros() > decision.Micros() })
	out := make([]Causal[Fact], n)
	for i := range out {
		f := *s.at(i)
		mut := isMutablePayload(f.Payload)
		if mut {
			f.Payload = clonePayload(f.Payload)
		}
		out[i] = Causal[Fact]{
			available: f.TS.Available,
			value:     f,
			sealed:    true,
			mutable:   mut,
		}
	}
	return out
}

func (s *Stream) startsDecision(i int) bool {
	return i == 0 || s.at(i).TS.Available != s.at(i-1).TS.Available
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
			out = append(out, NewDecisionTime(s.at(i).TS.Available.Micros()))
		}
	}
	return out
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
	return s.cloneRange(0, s.firstIndex(func(f *Fact) bool { return f.TS.Available.Micros() >= cutoff.Micros() }))
}

func (s *Stream) FilterFrom(start DecisionTime) *Stream {
	if s.Len() == 0 {
		return &Stream{}
	}
	return s.cloneRange(s.firstIndex(func(f *Fact) bool { return f.TS.Available.Micros() >= start.Micros() }), s.Len())
}
