package spec

import (
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type nyseCalendar struct{}

func (nyseCalendar) Name() string { return "NYSE" }

func (nyseCalendar) Is24x7() bool { return false }

func (nyseCalendar) TradingDateAt(utcMicros int64) timeline.Date {
	return timeline.DateFromNYMicros(timeline.UtcMicros(utcMicros))
}

func nthSundayOfMonth(year int, month time.Month, n int) timeline.Date {
	first := timeline.MakeDate(year, month, 1)
	delta := (7 - int(first.Weekday())) % 7
	return timeline.MakeDate(year, month, 1+delta+7*(n-1))
}

func lastSundayOfMonth(year int, month time.Month) timeline.Date {
	last := timeline.MakeDate(year, month+1, 0)
	return timeline.MakeDate(year, month, last.Day()-int(last.Weekday()))
}

func usDSTBounds(year int) (timeline.Date, timeline.Date) {
	if year >= 2007 {
		return nthSundayOfMonth(year, time.March, 2), nthSundayOfMonth(year, time.November, 1)
	}
	if year >= 1987 {
		return nthSundayOfMonth(year, time.April, 1), lastSundayOfMonth(year, time.October)
	}
	return lastSundayOfMonth(year, time.April), lastSundayOfMonth(year, time.October)
}

func nyOffsetHoursAtMidnight(d timeline.Date) int64 {
	if d.Year() <= 0 {
		return -5
	}
	start, end := usDSTBounds(d.Year())
	if d.After(start) && !d.After(end) {
		return -4
	}
	return -5
}

func (nyseCalendar) DayStartMicros(d timeline.Date) int64 {
	if d.IsZero() {
		return 0
	}
	utcMidnight := d.TimeUTC().UnixMicro()
	return utcMidnight - nyOffsetHoursAtMidnight(d)*3600*1_000_000
}

func (nyseCalendar) SessionOpenMicros(d timeline.Date) int64 {
	if d.IsZero() {
		return 0
	}
	return int64(d.USMarketOpenMicros())
}

func (c nyseCalendar) SessionCloseMicros(d timeline.Date) int64 {
	if d.IsZero() {
		return 0
	}
	regular := int64(d.USMarketCloseMicros())
	if c.isEarlyClose(d) {
		return regular - 3*3600*1_000_000
	}
	return regular
}

func (c nyseCalendar) isEarlyClose(d timeline.Date) bool {
	if !c.IsTradingDay(d) {
		return false
	}
	m, day, wd := d.Month(), d.Day(), d.Weekday()
	if m == time.November && wd == time.Friday && day >= 23 && day <= 29 {
		return true
	}
	if m == time.December && day == 24 && wd >= time.Monday && wd <= time.Thursday {
		return true
	}
	if m == time.July && day == 3 && wd >= time.Monday && wd <= time.Thursday {
		return true
	}
	return false
}

func (nyseCalendar) IsTradingDay(d timeline.Date) bool {
	if d.IsZero() {
		return false
	}
	wd := d.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	switch d.Int() {
	case 20121029, 20121030, 20181205, 20250109:
		return false
	}
	return !isNYSEFirstHalfHoliday(d) && !isNYSESecondHalfHoliday(d)
}

func (c nyseCalendar) AddTradingDays(d timeline.Date, n int) timeline.Date {
	return addTradingDaysWith(c, d, n)
}

func (c nyseCalendar) PrevOrSameTradingDay(d timeline.Date) timeline.Date {
	return prevOrSameTradingDayWith(c, d)
}

func (c nyseCalendar) NextOrSameTradingDay(d timeline.Date) timeline.Date {
	return nextOrSameTradingDayWith(c, d)
}

func (c nyseCalendar) ExRightsDate(recordDate timeline.Date) timeline.Date {
	if recordDate.IsZero() {
		return timeline.Date{}
	}
	return c.AddTradingDays(c.PrevOrSameTradingDay(recordDate), -1)
}

func easterSundayDate(year int) timeline.Date {
	a := year % 19
	b := year / 100
	c := year % 100
	d := b / 4
	e := b % 4
	f := (b + 8) / 25
	g := (b - f + 1) / 3
	h := (19*a + b - d - g + 15) % 30
	i := c / 4
	k := c % 4
	l := (32 + 2*e + 2*i - h - k) % 7
	m := (a + 11*h + 22*l) / 451
	month := (h + l - 7*m + 114) / 31
	day := ((h + l - 7*m + 114) % 31) + 1
	return timeline.MakeDate(year, time.Month(month), day)
}

func isObservedFixedWeekday(day int, wd time.Weekday, targetDay int) bool {
	return day == targetDay ||
		(day == targetDay-1 && wd == time.Friday) ||
		(day == targetDay+1 && wd == time.Monday)
}

func isNYSEJanHoliday(y, day int, wd time.Weekday) bool {
	if day == 1 || (day == 2 && wd == time.Monday) {
		return true
	}
	return y >= 1998 && wd == time.Monday && day >= 15 && day <= 21
}

func isNYSEFirstHalfHoliday(d timeline.Date) bool {
	y, day, wd := d.Year(), d.Day(), d.Weekday()
	switch d.Month() {
	case time.January:
		return isNYSEJanHoliday(y, day, wd)
	case time.February:
		return wd == time.Monday && day >= 15 && day <= 21
	case time.March, time.April:
		return d == easterSundayDate(y).AddDays(-2)
	case time.May:
		return wd == time.Monday && day >= 25 && day <= 31
	case time.June:
		return y >= 2022 && isObservedFixedWeekday(day, wd, 19)
	default:
		return false
	}
}

func isNYSESecondHalfHoliday(d timeline.Date) bool {
	day, wd := d.Day(), d.Weekday()
	switch d.Month() {
	case time.July:
		return isObservedFixedWeekday(day, wd, 4)
	case time.September:
		return wd == time.Monday && day >= 1 && day <= 7
	case time.November:
		return wd == time.Thursday && day >= 22 && day <= 28
	case time.December:
		return isObservedFixedWeekday(day, wd, 25)
	default:
		return false
	}
}
