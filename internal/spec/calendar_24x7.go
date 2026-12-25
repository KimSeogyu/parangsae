package spec

import (
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrUnknownCalendar = errors.New("spec: unknown calendar")

type Calendar interface {
	Name() string
	Is24x7() bool
	TradingDateAt(utcMicros int64) timeline.Date
	DayStartMicros(d timeline.Date) int64
	SessionOpenMicros(d timeline.Date) int64
	SessionCloseMicros(d timeline.Date) int64
	IsTradingDay(d timeline.Date) bool
	AddTradingDays(d timeline.Date, n int) timeline.Date
	PrevOrSameTradingDay(d timeline.Date) timeline.Date
	NextOrSameTradingDay(d timeline.Date) timeline.Date
	ExRightsDate(recordDate timeline.Date) timeline.Date
}

func CalendarByName(name string) (Calendar, error) {
	switch name {
	case "KRX":
		return krxCalendar{}, nil
	case "NYSE":
		return nyseCalendar{}, nil
	case "24x7":
		return calendar24x7{}, nil
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnknownCalendar, name)
	}
}

type calendar24x7 struct{}

func (calendar24x7) Name() string { return "24x7" }

func (calendar24x7) Is24x7() bool { return true }

func (calendar24x7) TradingDateAt(utcMicros int64) timeline.Date {
	return timeline.DateFromUTCMicros(timeline.UtcMicros(utcMicros))
}

func (calendar24x7) DayStartMicros(d timeline.Date) int64 {
	if d.IsZero() {
		return 0
	}
	return d.TimeUTC().UnixMicro()
}

func (c calendar24x7) SessionOpenMicros(d timeline.Date) int64 {
	return c.DayStartMicros(d)
}

func (c calendar24x7) SessionCloseMicros(d timeline.Date) int64 {
	if d.IsZero() {
		return 0
	}
	return c.DayStartMicros(d) + 86_400_000_000
}

func (calendar24x7) IsTradingDay(d timeline.Date) bool {
	return !d.IsZero()
}

func (calendar24x7) AddTradingDays(d timeline.Date, n int) timeline.Date {
	if d.IsZero() {
		return timeline.Date{}
	}
	return d.AddDays(n)
}

func (calendar24x7) PrevOrSameTradingDay(d timeline.Date) timeline.Date {
	return d
}

func (calendar24x7) NextOrSameTradingDay(d timeline.Date) timeline.Date {
	return d
}

func (calendar24x7) ExRightsDate(recordDate timeline.Date) timeline.Date {
	if recordDate.IsZero() {
		return timeline.Date{}
	}
	return recordDate.AddDays(-1)
}
