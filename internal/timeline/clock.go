package timeline

import (
	"errors"
	"fmt"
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
	SourceEvent     int64
	SourceAvailable int64
	LocalReceived   int64
	IngestSeq       uint64
}

type Date struct {
	year  int
	month time.Month
	day   int
}

var (
	ErrInvalidDate          = errors.New("timeline: invalid date")
	ErrInvalidTimestamp     = errors.New("timeline: non-positive timestamp")
	ErrAcausalTimestamp     = errors.New("timeline: available timestamp precedes event timestamp")
	ErrInvalidMutation      = errors.New("timeline: future mutation violated causal boundary")
	ErrInvalidFactKind      = errors.New("timeline: invalid fact kind")
	ErrInvalidMetricUnit    = errors.New("timeline: invalid metric unit")
	ErrInvalidSeriesPayload = errors.New("timeline: invalid series payload")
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

const daysInEveryMonth = 28

func isMonthDay(month time.Month, day int) bool {
	return month >= time.January && month <= time.December && day >= 1 && day <= daysInEveryMonth
}

func MakeDate(year int, month time.Month, day int) Date {
	if isMonthDay(month, day) {
		return Date{year: year, month: month, day: day}
	}
	t := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	return Date{year: t.Year(), month: t.Month(), day: t.Day()}
}

func DateFromKSTMicros(us UtcMicros) Date {
	t := time.UnixMicro(int64(us)).In(kstZone)
	return Date{year: t.Year(), month: t.Month(), day: t.Day()}
}

func DateFromUTCMicros(us UtcMicros) Date {
	t := time.UnixMicro(int64(us)).UTC()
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
func (d Date) Compact() string       { return fmt.Sprintf("%04d%02d%02d", d.year, int(d.month), d.day) }
func (d Date) Int() int              { return d.year*10000 + int(d.month)*100 + d.day }
func decimalDigit(v, unit int) byte  { return '0' + byte(v/unit%10) }

func (d Date) ISO() string {
	y, m, day := d.year, int(d.month), d.day
	if y < 0 || y > 9999 {
		return fmt.Sprintf("%04d-%02d-%02d", y, m, day)
	}
	return string([]byte{
		decimalDigit(y, 1000), decimalDigit(y, 100), decimalDigit(y, 10), decimalDigit(y, 1), '-',
		decimalDigit(m, 10), decimalDigit(m, 1), '-', decimalDigit(day, 10), decimalDigit(day, 1),
	})
}

func (d Date) AddDays(n int) Date {
	if isMonthDay(d.month, d.day+n) {
		return Date{year: d.year, month: d.month, day: d.day + n}
	}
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
