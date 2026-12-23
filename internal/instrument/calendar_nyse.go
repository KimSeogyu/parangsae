package instrument

import (
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	usTwoDaySettlementStart = timeline.MakeDate(2017, time.September, 5)
	usOneDaySettlementStart = timeline.MakeDate(2024, time.May, 28)
)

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

func IsNYSETradingDay(d timeline.Date) bool {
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

func AddNYSETradingDays(d timeline.Date, n int) timeline.Date {
	if d.IsZero() {
		return timeline.Date{}
	}
	cur := d
	step := 1
	rem := n
	if n < 0 {
		step = -1
		rem = -n
	}
	for rem > 0 {
		cur = cur.AddDays(step)
		if IsNYSETradingDay(cur) {
			rem--
		}
	}
	return cur
}

func USSettlementDate(tradeDate timeline.Date) timeline.Date {
	switch {
	case tradeDate.Before(usTwoDaySettlementStart):
		return AddNYSETradingDays(tradeDate, 3)
	case tradeDate.Before(usOneDaySettlementStart):
		return AddNYSETradingDays(tradeDate, 2)
	default:
		return AddNYSETradingDays(tradeDate, 1)
	}
}
