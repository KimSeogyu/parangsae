package instrument

import (
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func IsKRXTradingDay(d timeline.Date) bool {
	if d.IsZero() {
		return false
	}
	y := d.Year()
	if y >= krxCalendarFirstYear && y <= krxCalendarLastYear {
		return !krxClosures2013To2030.isClosed(d)
	}
	return isKRXTradingDayFallback(d)
}

func isMondaySubstitute(wd time.Weekday, day, base int) bool {
	return wd == time.Monday && (day == base+1 || day == base+2)
}

func isKRXFirstHalfFallback(d timeline.Date) bool {
	y, day, wd := d.Year(), d.Day(), d.Weekday()
	switch d.Month() {
	case time.January:
		return day == 1
	case time.March:
		return day == 1 || (y >= 2022 && isMondaySubstitute(wd, day, 1))
	case time.May:
		return day == 1 || day == 5 || (y >= 2014 && isMondaySubstitute(wd, day, 5))
	case time.June:
		return day == 6
	default:
		return false
	}
}

func isKRXOctoberFallback(y, day int, wd time.Weekday) bool {
	if day == 3 || (y >= 2021 && isMondaySubstitute(wd, day, 3)) {
		return true
	}
	if y > 1990 && y < 2013 {
		return false
	}
	return day == 9 || (y >= 2021 && isMondaySubstitute(wd, day, 9))
}

func isKRXDecemberFallback(y, day int, wd time.Weekday) bool {
	if day == 25 || (y >= 2023 && isMondaySubstitute(wd, day, 25)) {
		return true
	}
	return day == 31 || ((day == 29 || day == 30) && wd == time.Friday)
}

func isKRXSecondHalfFallback(d timeline.Date) bool {
	y, day, wd := d.Year(), d.Day(), d.Weekday()
	switch d.Month() {
	case time.July:
		return y >= 2026 && (day == 17 || isMondaySubstitute(wd, day, 17))
	case time.August:
		return day == 15 || (y >= 2021 && isMondaySubstitute(wd, day, 15))
	case time.October:
		return isKRXOctoberFallback(y, day, wd)
	case time.December:
		return isKRXDecemberFallback(y, day, wd)
	default:
		return false
	}
}

func isKRXTradingDayFallback(d timeline.Date) bool {
	wd := d.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	return !isKRXFirstHalfFallback(d) && !isKRXSecondHalfFallback(d)
}

func AddKRXTradingDays(d timeline.Date, n int) timeline.Date {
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
		if IsKRXTradingDay(cur) {
			rem--
		}
	}
	return cur
}

func PrevOrSameKRXTradingDay(d timeline.Date) timeline.Date {
	if d.IsZero() {
		return timeline.Date{}
	}
	cur := d
	for !IsKRXTradingDay(cur) {
		cur = cur.AddDays(-1)
	}
	return cur
}

func NextOrSameKRXTradingDay(d timeline.Date) timeline.Date {
	if d.IsZero() {
		return timeline.Date{}
	}
	cur := d
	for !IsKRXTradingDay(cur) {
		cur = cur.AddDays(1)
	}
	return cur
}

func KRXExRightsDate(recordDate timeline.Date) timeline.Date {
	if recordDate.IsZero() {
		return timeline.Date{}
	}
	return AddKRXTradingDays(PrevOrSameKRXTradingDay(recordDate), -1)
}
