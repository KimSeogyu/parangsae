package timeline

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type UtcMicros int64

type EventTs struct{ us UtcMicros }
type AvailableTs struct{ us UtcMicros }
type ReceivedTs struct{ us UtcMicros }
type DecisionTime struct{ us UtcMicros }

func NewEventTs(us UtcMicros) EventTs           { return EventTs{us: us} }
func NewAvailableTs(us UtcMicros) AvailableTs   { return AvailableTs{us: us} }
func NewReceivedTs(us UtcMicros) ReceivedTs     { return ReceivedTs{us: us} }
func NewDecisionTime(us UtcMicros) DecisionTime { return DecisionTime{us: us} }

func (t EventTs) Micros() UtcMicros      { return t.us }
func (t AvailableTs) Micros() UtcMicros  { return t.us }
func (t ReceivedTs) Micros() UtcMicros   { return t.us }
func (t DecisionTime) Micros() UtcMicros { return t.us }

type Timestamps struct {
	Event     EventTs
	Available AvailableTs
	Received  ReceivedTs
}

type Date struct {
	year  int
	month time.Month
	day   int
}

var ErrInvalidDate = errors.New("timeline: invalid date")

func ParseDate(raw string) (Date, error) {
	s := strings.TrimSpace(raw)
	var t time.Time
	var err error
	switch len(s) {
	case 8:
		t, err = time.Parse("20060102", s)
	case 10:
		t, err = time.Parse("2006-01-02", s)
	default:
		return Date{}, fmt.Errorf("%w: %q", ErrInvalidDate, raw)
	}
	if err != nil {
		return Date{}, fmt.Errorf("%w: %q", ErrInvalidDate, raw)
	}
	return Date{year: t.Year(), month: t.Month(), day: t.Day()}, nil
}

func MakeDate(year int, month time.Month, day int) Date {
	t := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	return Date{year: t.Year(), month: t.Month(), day: t.Day()}
}

func (d Date) IsZero() bool          { return d.year == 0 }
func (d Date) Year() int             { return d.year }
func (d Date) Month() time.Month     { return d.month }
func (d Date) Day() int              { return d.day }
func (d Date) TimeUTC() time.Time    { return time.Date(d.year, d.month, d.day, 0, 0, 0, 0, time.UTC) }
func (d Date) Weekday() time.Weekday { return d.TimeUTC().Weekday() }
func (d Date) ISO() string           { return fmt.Sprintf("%04d-%02d-%02d", d.year, int(d.month), d.day) }
func (d Date) Compact() string       { return fmt.Sprintf("%04d%02d%02d", d.year, int(d.month), d.day) }
func (d Date) Int() int              { return d.year*10000 + int(d.month)*100 + d.day }
func (d Date) AddDays(n int) Date {
	t := d.TimeUTC().AddDate(0, 0, n)
	return Date{year: t.Year(), month: t.Month(), day: t.Day()}
}
func (d Date) Before(o Date) bool { return d.Int() < o.Int() }
func (d Date) After(o Date) bool  { return d.Int() > o.Int() }
func (d Date) Compare(o Date) int { return d.Int() - o.Int() }

func (d Date) DaysSince(o Date) int64 {
	return (d.TimeUTC().Unix() - o.TimeUTC().Unix()) / 86400
}

func (d Date) KSTMarketOpenMicros() UtcMicros {
	t := time.Date(d.year, d.month, d.day, 0, 0, 0, 0, time.UTC)
	return UtcMicros(t.UnixMicro())
}

func (d Date) KSTMarketCloseMicros() UtcMicros {
	t := time.Date(d.year, d.month, d.day, 6, 30, 0, 0, time.UTC)
	return UtcMicros(t.UnixMicro())
}

func (d Date) USMarketCloseMicros() UtcMicros {
	t := time.Date(d.year, d.month, d.day, 21, 0, 0, 0, time.UTC)
	return UtcMicros(t.UnixMicro())
}

type Observation[T any] struct {
	ts    Timestamps
	value T
}

func NewObservation[T any](ts Timestamps, value T) Observation[T] {
	return Observation[T]{ts: ts, value: value}
}

func (o Observation[T]) Timestamps() Timestamps { return o.ts }
func (o Observation[T]) RawValue() T            { return o.value }

type Causal[T any] struct {
	available AvailableTs
	value     T
	sealed    bool
}

func (o Observation[T]) CausalAt(decision DecisionTime) (Causal[T], bool) {
	if o.ts.Available.Micros() > decision.Micros() {
		return Causal[T]{}, false
	}
	return Causal[T]{
		available: o.ts.Available,
		value:     o.value,
		sealed:    true,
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
)

type Fact struct {
	TS      Timestamps
	Seq     uint64
	Symbol  string
	Kind    FactKind
	Payload any
}

type Stream struct {
	facts []Fact
}

func NewStream(facts []Fact) *Stream {
	cp := make([]Fact, len(facts))
	copy(cp, facts)
	sort.SliceStable(cp, func(i, j int) bool {
		if cp[i].TS.Available.Micros() != cp[j].TS.Available.Micros() {
			return cp[i].TS.Available.Micros() < cp[j].TS.Available.Micros()
		}
		if cp[i].TS.Event.Micros() != cp[j].TS.Event.Micros() {
			return cp[i].TS.Event.Micros() < cp[j].TS.Event.Micros()
		}
		return cp[i].Seq < cp[j].Seq
	})
	return &Stream{facts: cp}
}

func (s *Stream) Len() int { return len(s.facts) }

func (s *Stream) CausalSlice(decision DecisionTime) []Causal[Fact] {
	n := sort.Search(len(s.facts), func(i int) bool {
		return s.facts[i].TS.Available.Micros() > decision.Micros()
	})
	out := make([]Causal[Fact], n)
	for i := 0; i < n; i++ {
		out[i] = Causal[Fact]{
			available: s.facts[i].TS.Available,
			value:     s.facts[i],
			sealed:    true,
		}
	}
	return out
}

func (s *Stream) DecisionTimes() []DecisionTime {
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
	n := sort.Search(len(s.facts), func(i int) bool {
		return s.facts[i].TS.Available.Micros() >= cutoff.Micros()
	})
	cp := make([]Fact, n)
	copy(cp, s.facts[:n])
	return &Stream{facts: cp}
}

func (s *Stream) MutateAfter(cutoff DecisionTime, mutate func(Fact) Fact) *Stream {
	cp := make([]Fact, len(s.facts))
	for i, f := range s.facts {
		if f.TS.Available.Micros() > cutoff.Micros() {
			cp[i] = mutate(f)
		} else {
			cp[i] = f
		}
	}
	return NewStream(cp)
}
