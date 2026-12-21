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

var (
	ErrInvalidDate      = errors.New("timeline: invalid date")
	ErrInvalidTimestamp = errors.New("timeline: non-positive timestamp")
	ErrAcausalTimestamp = errors.New("timeline: available timestamp precedes event timestamp")
	ErrInvalidMutation  = errors.New("timeline: future mutation violated causal boundary")
)

var kstZone = time.FixedZone("KST", 9*3600)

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

func DateFromKSTMicros(us UtcMicros) Date {
	t := time.UnixMicro(int64(us)).In(kstZone)
	return Date{year: t.Year(), month: t.Month(), day: t.Day()}
}

func nthSundayOfMonth(year int, month time.Month, n int) Date {
	first := MakeDate(year, month, 1)
	delta := (7 - int(first.Weekday())) % 7
	return Date{year: year, month: month, day: 1 + delta + 7*(n-1)}
}

func lastSundayOfMonth(year int, month time.Month) Date {
	last := MakeDate(year, month+1, 0)
	return Date{year: year, month: month, day: last.day - int(last.Weekday())}
}

func usDSTBounds(year int) (Date, Date) {
	if year >= 2007 {
		return nthSundayOfMonth(year, time.March, 2), nthSundayOfMonth(year, time.November, 1)
	}
	if year >= 1987 {
		return nthSundayOfMonth(year, time.April, 1), lastSundayOfMonth(year, time.October)
	}
	return lastSundayOfMonth(year, time.April), lastSundayOfMonth(year, time.October)
}

func isUSDST(d Date) bool {
	if d.IsZero() {
		return false
	}
	start, end := usDSTBounds(d.year)
	return !d.Before(start) && d.Before(end)
}

func DateFromNYMicros(us UtcMicros) Date {
	utc := time.UnixMicro(int64(us)).UTC()
	y := utc.Year()
	offset := -5 * time.Hour
	if y > 0 {
		start, end := usDSTBounds(y)
		springUs := UtcMicros(time.Date(start.year, start.month, start.day, 7, 0, 0, 0, time.UTC).UnixMicro())
		fallUs := UtcMicros(time.Date(end.year, end.month, end.day, 6, 0, 0, 0, time.UTC).UnixMicro())
		if us >= springUs && us < fallUs {
			offset = -4 * time.Hour
		}
	}
	ny := utc.Add(offset)
	return Date{year: ny.Year(), month: ny.Month(), day: ny.Day()}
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

func (d Date) KSTDayStartMicros() UtcMicros {
	t := time.Date(d.year, d.month, d.day, 0, 0, 0, 0, kstZone)
	return UtcMicros(t.UnixMicro())
}

func (d Date) KSTMarketOpenMicros() UtcMicros {
	t := time.Date(d.year, d.month, d.day, 0, 0, 0, 0, time.UTC)
	return UtcMicros(t.UnixMicro())
}

func (d Date) KSTMarketCloseMicros() UtcMicros {
	t := time.Date(d.year, d.month, d.day, 6, 30, 0, 0, time.UTC)
	return UtcMicros(t.UnixMicro())
}

func (d Date) USMarketOpenMicros() UtcMicros {
	hour := 14
	if isUSDST(d) {
		hour = 13
	}
	t := time.Date(d.year, d.month, d.day, hour, 30, 0, 0, time.UTC)
	return UtcMicros(t.UnixMicro())
}

func (d Date) USMarketCloseMicros() UtcMicros {
	hour := 21
	if isUSDST(d) {
		hour = 20
	}
	t := time.Date(d.year, d.month, d.day, hour, 0, 0, 0, time.UTC)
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
	return a.Seq < b.Seq
}

type Stream struct {
	facts []Fact
}

type StreamCursor struct {
	stream *Stream
	idx    int
}

func NewStream(facts []Fact) (*Stream, error) {
	for _, f := range facts {
		if err := validateFactTS(f); err != nil {
			return nil, err
		}
	}
	cp := make([]Fact, len(facts))
	copy(cp, facts)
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
	return Causal[Fact]{
		available: f.TS.Available,
		value:     f,
		sealed:    true,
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
		out[i] = Causal[Fact]{
			available: s.facts[i].TS.Available,
			value:     s.facts[i],
			sealed:    true,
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
	copy(cp, s.facts[:n])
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
	copy(cp, s.facts[n:])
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
	copy(cp[:split], s.facts[:split])
	needsSort := false
	for i := split; i < len(s.facts); i++ {
		mf := mutate(s.facts[i])
		if err := validateFactTS(mf); err != nil {
			return nil, err
		}
		if mf.TS.Available.Micros() <= cutoff.Micros() {
			return nil, ErrInvalidMutation
		}
		cp[i] = mf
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
