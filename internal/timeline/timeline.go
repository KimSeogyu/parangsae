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
	facts []Fact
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
	return len(s.facts)
}

func (s *Stream) FirstAvailable() (AvailableTs, bool) {
	if s == nil || len(s.facts) == 0 {
		return AvailableTs{}, false
	}
	return s.facts[0].TS.Available, true
}

func (s *Stream) LastAvailable() (AvailableTs, bool) {
	if s == nil || len(s.facts) == 0 {
		return AvailableTs{}, false
	}
	return s.facts[len(s.facts)-1].TS.Available, true
}

func (s *Stream) Cursor() StreamCursor {
	return StreamCursor{stream: s}
}

func (c *StreamCursor) NextAt(decision DecisionTime) (Causal[Fact], bool) {
	if c.stream == nil || c.idx >= len(c.stream.facts) {
		return Causal[Fact]{}, false
	}
	f := c.stream.facts[c.idx]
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
	if s == nil || len(s.facts) == 0 {
		return nil
	}
	n := sort.Search(len(s.facts), func(i int) bool {
		return s.facts[i].TS.Available.Micros() > decision.Micros()
	})
	out := make([]Causal[Fact], n)
	for i := 0; i < n; i++ {
		f := s.facts[i]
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

func (s *Stream) DecisionTimes() []DecisionTime {
	if s == nil || len(s.facts) == 0 {
		return nil
	}
	var out []DecisionTime
	var last UtcMicros
	for i, f := range s.facts {
		av := f.TS.Available.Micros()
		if i == 0 || av != last {
			out = append(out, NewDecisionTime(av))
			last = av
		}
	}
	return out
}

func (s *Stream) FilterBefore(cutoff DecisionTime) *Stream {
	if s == nil || len(s.facts) == 0 {
		return &Stream{}
	}
	n := sort.Search(len(s.facts), func(i int) bool {
		return s.facts[i].TS.Available.Micros() >= cutoff.Micros()
	})
	cp := make([]Fact, n)
	for i := 0; i < n; i++ {
		cp[i] = cloneFact(s.facts[i])
	}
	return &Stream{facts: cp}
}

func (s *Stream) FilterFrom(start DecisionTime) *Stream {
	if s == nil || len(s.facts) == 0 {
		return &Stream{}
	}
	n := sort.Search(len(s.facts), func(i int) bool {
		return s.facts[i].TS.Available.Micros() >= start.Micros()
	})
	cp := make([]Fact, len(s.facts)-n)
	for i := n; i < len(s.facts); i++ {
		cp[i-n] = cloneFact(s.facts[i])
	}
	return &Stream{facts: cp}
}

func (s *Stream) MutateAfter(cutoff DecisionTime, mutate func(Fact) Fact) (*Stream, error) {
	if s == nil || len(s.facts) == 0 {
		return &Stream{}, nil
	}
	split := sort.Search(len(s.facts), func(i int) bool {
		return s.facts[i].TS.Available.Micros() > cutoff.Micros()
	})
	cp := make([]Fact, len(s.facts))
	for i := 0; i < split; i++ {
		cp[i] = cloneFact(s.facts[i])
	}
	needsSort := false
	for i := split; i < len(s.facts); i++ {
		mf := mutate(cloneFact(s.facts[i]))
		if err := validateFactTS(mf); err != nil {
			return nil, err
		}
		if mf.TS.Available.Micros() <= cutoff.Micros() {
			return nil, ErrInvalidMutation
		}
		cp[i] = cloneFact(mf)
		if i > split && factLess(cp[i], cp[i-1]) {
			needsSort = true
		}
	}
	if needsSort {
		tail := cp[split:]
		sort.SliceStable(tail, func(i, j int) bool {
			return factLess(tail[i], tail[j])
		})
	}
	return &Stream{facts: cp}, nil
}
