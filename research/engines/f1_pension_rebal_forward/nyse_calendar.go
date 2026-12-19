package f1_pension_rebal_forward

import (
	"errors"
	"fmt"
	"time"
)

const (
	nyseMinYear = 2014
	nyseMaxYear = 2030
)

var ErrBeforeCalendarBounds = errors.New("date before NYSE calendar bounds")

var nyseSpecialClosures = map[string]bool{
	"2018-12-05": true,
	"2025-01-09": true,
}

var nyseHolidayCache = buildNYSEHolidaySet(nyseMinYear, nyseMaxYear)

func buildNYSEHolidaySet(minYear, maxYear int) map[string]bool {
	holidays := make(map[string]bool)
	for y := minYear; y <= maxYear; y++ {
		ny := time.Date(y, time.January, 1, 0, 0, 0, 0, time.UTC)
		if ny.Weekday() == time.Sunday {
			holidays[ny.AddDate(0, 0, 1).Format("2006-01-02")] = true
		} else if ny.Weekday() != time.Saturday {
			holidays[ny.Format("2006-01-02")] = true
		}

		holidays[nthWeekdayOfMonth(y, time.January, time.Monday, 3).Format("2006-01-02")] = true
		holidays[nthWeekdayOfMonth(y, time.February, time.Monday, 3).Format("2006-01-02")] = true

		easter := easterSundayUTC(y)
		holidays[easter.AddDate(0, 0, -2).Format("2006-01-02")] = true

		holidays[lastWeekdayOfMonth(y, time.May, time.Monday).Format("2006-01-02")] = true

		if y >= 2022 {
			addObservedFixed(holidays, time.Date(y, time.June, 19, 0, 0, 0, 0, time.UTC))
		}

		addObservedFixed(holidays, time.Date(y, time.July, 4, 0, 0, 0, 0, time.UTC))
		holidays[nthWeekdayOfMonth(y, time.September, time.Monday, 1).Format("2006-01-02")] = true
		holidays[nthWeekdayOfMonth(y, time.November, time.Thursday, 4).Format("2006-01-02")] = true
		addObservedFixed(holidays, time.Date(y, time.December, 25, 0, 0, 0, 0, time.UTC))
	}
	for d := range nyseSpecialClosures {
		holidays[d] = true
	}
	return holidays
}

func addObservedFixed(dst map[string]bool, d time.Time) {
	switch d.Weekday() {
	case time.Saturday:
		dst[d.AddDate(0, 0, -1).Format("2006-01-02")] = true
	case time.Sunday:
		dst[d.AddDate(0, 0, 1).Format("2006-01-02")] = true
	default:
		dst[d.Format("2006-01-02")] = true
	}
}

func nthWeekdayOfMonth(year int, month time.Month, wd time.Weekday, n int) time.Time {
	first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	offset := (int(wd) - int(first.Weekday()) + 7) % 7
	return first.AddDate(0, 0, offset+7*(n-1))
}

func lastWeekdayOfMonth(year int, month time.Month, wd time.Weekday) time.Time {
	last := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC)
	offset := (int(last.Weekday()) - int(wd) + 7) % 7
	return last.AddDate(0, 0, -offset)
}

func easterSundayUTC(year int) time.Time {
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

func parseDateUTC(date string) (time.Time, error) {
	tm, err := time.Parse("2006-01-02", date)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid date %q: %w", date, err)
	}
	if tm.Year() < nyseMinYear || tm.Year() > nyseMaxYear {
		return time.Time{}, fmt.Errorf("date %s outside NYSE calendar bounds %d..%d", date, nyseMinYear, nyseMaxYear)
	}
	return tm.UTC(), nil
}

func IsNYSETradingDay(tm time.Time) bool {
	wd := tm.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	return !nyseHolidayCache[tm.Format("2006-01-02")]
}

func IsNYSETradingDate(date string) (bool, error) {
	tm, err := parseDateUTC(date)
	if err != nil {
		return false, err
	}
	return IsNYSETradingDay(tm), nil
}

func NextNYSETradingDay(date string) (string, error) {
	tm, err := parseDateUTC(date)
	if err != nil {
		return "", err
	}
	cand := tm.AddDate(0, 0, 1)
	for i := 0; i < 15; i++ {
		if cand.Year() > nyseMaxYear {
			return "", fmt.Errorf("next trading day past %d from %s", nyseMaxYear, date)
		}
		if IsNYSETradingDay(cand) {
			return cand.Format("2006-01-02"), nil
		}
		cand = cand.AddDate(0, 0, 1)
	}
	return "", fmt.Errorf("no NYSE trading day found within 15 days after %s", date)
}

func TDToMonthEnd(date string) (int, error) {
	tm, err := parseDateUTC(date)
	if err != nil {
		return -1, err
	}
	if !IsNYSETradingDay(tm) {
		return -1, fmt.Errorf("date %s is not an NYSE trading day", date)
	}
	last := time.Date(tm.Year(), tm.Month()+1, 0, 0, 0, 0, 0, time.UTC)
	count := 0
	for cur := tm.AddDate(0, 0, 1); !cur.After(last); cur = cur.AddDate(0, 0, 1) {
		if IsNYSETradingDay(cur) {
			count++
		}
	}
	return count, nil
}

func TDFromMonthStart(date string) (int, error) {
	tm, err := parseDateUTC(date)
	if err != nil {
		return -1, err
	}
	if !IsNYSETradingDay(tm) {
		return -1, fmt.Errorf("date %s is not an NYSE trading day", date)
	}
	first := time.Date(tm.Year(), tm.Month(), 1, 0, 0, 0, 0, time.UTC)
	count := 0
	for cur := first; !cur.After(tm); cur = cur.AddDate(0, 0, 1) {
		if IsNYSETradingDay(cur) {
			count++
		}
	}
	return count, nil
}

func PrevMonthEndTradingDay(date string) (string, error) {
	tm, err := parseDateUTC(date)
	if err != nil {
		return "", err
	}
	cur := time.Date(tm.Year(), tm.Month(), 0, 0, 0, 0, 0, time.UTC)
	if cur.Year() < nyseMinYear {
		return "", fmt.Errorf("%w: previous month end for %s", ErrBeforeCalendarBounds, date)
	}
	for i := 0; i < 15; i++ {
		if IsNYSETradingDay(cur) {
			return cur.Format("2006-01-02"), nil
		}
		cur = cur.AddDate(0, 0, -1)
	}
	return "", fmt.Errorf("no previous month end trading day found for %s", date)
}

func ListNYSETradingDays(startInclusive, endInclusive string) ([]string, error) {
	st, err := parseDateUTC(startInclusive)
	if err != nil {
		return nil, err
	}
	en, err := parseDateUTC(endInclusive)
	if err != nil {
		return nil, err
	}
	if en.Before(st) {
		return nil, fmt.Errorf("end date %s before start date %s", endInclusive, startInclusive)
	}
	out := make([]string, 0)
	for cur := st; !cur.After(en); cur = cur.AddDate(0, 0, 1) {
		if IsNYSETradingDay(cur) {
			out = append(out, cur.Format("2006-01-02"))
		}
	}
	return out, nil
}
