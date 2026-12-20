package lftqvqm

import (
	"sync"
	"time"
)

var (
	nyseHolidayMu    sync.RWMutex
	nyseHolidayCache = make(map[int]map[string]bool)
)

func easterSunday(year int) time.Time {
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
	return time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
}

func observedHoliday(t time.Time) time.Time {
	switch t.Weekday() {
	case time.Saturday:
		return t.AddDate(0, 0, -1)
	case time.Sunday:
		return t.AddDate(0, 0, 1)
	default:
		return t
	}
}

func nthWeekdayOfMonth(year int, month time.Month, wd time.Weekday, n int) time.Time {
	first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	offset := (int(wd) - int(first.Weekday()) + 7) % 7
	return first.AddDate(0, 0, offset+7*(n-1))
}

func lastWeekdayOfMonth(year int, month time.Month, wd time.Weekday) time.Time {
	nextMonth := time.Date(year, month+1, 1, 0, 0, 0, 0, time.UTC)
	last := nextMonth.AddDate(0, 0, -1)
	offset := (int(last.Weekday()) - int(wd) + 7) % 7
	return last.AddDate(0, 0, -offset)
}

func buildNYSEHolidaysForYear(year int) map[string]bool {
	h := make(map[string]bool)
	add := func(t time.Time) {
		h[t.Format("2006-01-02")] = true
	}

	newYears := time.Date(year, time.January, 1, 0, 0, 0, 0, time.UTC)
	if newYears.Weekday() == time.Sunday {
		add(newYears.AddDate(0, 0, 1))
	} else if newYears.Weekday() != time.Saturday {
		add(newYears)
	}

	add(nthWeekdayOfMonth(year, time.January, time.Monday, 3))
	add(nthWeekdayOfMonth(year, time.February, time.Monday, 3))
	add(easterSunday(year).AddDate(0, 0, -2))
	add(lastWeekdayOfMonth(year, time.May, time.Monday))

	if year >= 2022 {
		add(observedHoliday(time.Date(year, time.June, 19, 0, 0, 0, 0, time.UTC)))
	}

	add(observedHoliday(time.Date(year, time.July, 4, 0, 0, 0, 0, time.UTC)))
	add(nthWeekdayOfMonth(year, time.September, time.Monday, 1))
	add(nthWeekdayOfMonth(year, time.November, time.Thursday, 4))
	add(observedHoliday(time.Date(year, time.December, 25, 0, 0, 0, 0, time.UTC)))

	if year == 2018 {
		add(time.Date(2018, time.December, 5, 0, 0, 0, 0, time.UTC))
	}
	if year == 2025 {
		add(time.Date(2025, time.January, 9, 0, 0, 0, 0, time.UTC))
	}

	return h
}

func getNYSEHolidays(year int) map[string]bool {
	nyseHolidayMu.RLock()
	h, ok := nyseHolidayCache[year]
	nyseHolidayMu.RUnlock()
	if ok {
		return h
	}
	built := buildNYSEHolidaysForYear(year)
	nyseHolidayMu.Lock()
	nyseHolidayCache[year] = built
	nyseHolidayMu.Unlock()
	return built
}

func IsNYSETradingDay(d time.Time) bool {
	utc := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
	wd := utc.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	h := getNYSEHolidays(utc.Year())
	return !h[utc.Format("2006-01-02")]
}

func TDToMonthEnd(d time.Time) int {
	utc := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
	targetMonth := utc.Month()
	count := 0
	for cur := utc.AddDate(0, 0, 1); cur.Month() == targetMonth; cur = cur.AddDate(0, 0, 1) {
		if IsNYSETradingDay(cur) {
			count++
		}
	}
	return count
}

func TDFromMonthStart(d time.Time) int {
	utc := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
	targetMonth := utc.Month()
	count := 0
	for cur := time.Date(utc.Year(), targetMonth, 1, 0, 0, 0, 0, time.UTC); cur.Before(utc); cur = cur.AddDate(0, 0, 1) {
		if IsNYSETradingDay(cur) {
			count++
		}
	}
	return count
}

func NextNYSETradingDay(d time.Time) time.Time {
	cur := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
	for !IsNYSETradingDay(cur) {
		cur = cur.AddDate(0, 0, 1)
	}
	return cur
}

func PrevNYSETradingDay(d time.Time) time.Time {
	cur := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	for !IsNYSETradingDay(cur) {
		cur = cur.AddDate(0, 0, -1)
	}
	return cur
}

func IsSmartQuarterlyMonthEnd(dateStr string) bool {
	d, err := time.Parse("2006-01-02", dateStr)
	if err != nil {
		return false
	}
	switch d.Month() {
	case time.February, time.May, time.August, time.November:
	default:
		return false
	}
	if !IsNYSETradingDay(d) {
		return false
	}
	return TDToMonthEnd(d) == 0
}
