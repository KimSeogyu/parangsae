package spec

import (
	"sort"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type krxSubRule uint8

const (
	krxSubNone krxSubRule = iota
	krxSubSunOrOverlap
	krxSubSatSunOrOverlap
)

type krxLunarAnchors struct {
	year         int
	seollalMonth time.Month
	seollalDay   int
	buddhaMonth  time.Month
	buddhaDay    int
	chuseokMonth time.Month
	chuseokDay   int
}

func krxLunarTable() [18]krxLunarAnchors {
	return [18]krxLunarAnchors{
		{2013, time.February, 10, time.May, 17, time.September, 19},
		{2014, time.January, 31, time.May, 6, time.September, 8},
		{2015, time.February, 19, time.May, 25, time.September, 27},
		{2016, time.February, 8, time.May, 14, time.September, 15},
		{2017, time.January, 28, time.May, 3, time.October, 4},
		{2018, time.February, 16, time.May, 22, time.September, 24},
		{2019, time.February, 5, time.May, 12, time.September, 13},
		{2020, time.January, 25, time.April, 30, time.October, 1},
		{2021, time.February, 12, time.May, 19, time.September, 21},
		{2022, time.February, 1, time.May, 8, time.September, 10},
		{2023, time.January, 22, time.May, 27, time.September, 29},
		{2024, time.February, 10, time.May, 15, time.September, 17},
		{2025, time.January, 29, time.May, 5, time.October, 6},
		{2026, time.February, 17, time.May, 24, time.September, 25},
		{2027, time.February, 7, time.May, 13, time.September, 15},
		{2028, time.January, 27, time.May, 2, time.October, 3},
		{2029, time.February, 13, time.May, 20, time.September, 22},
		{2030, time.February, 3, time.May, 9, time.September, 12},
	}
}

func krxSpecialClosures() [20]int {
	return [20]int{
		20140604,
		20150814,
		20160413,
		20160506,
		20170509,
		20171002,
		20180613,
		20200415,
		20200817,
		20220309,
		20220601,
		20231002,
		20240410,
		20241001,
		20250127,
		20250603,
		20260603,
		20280412,
		20300327,
		20300612,
	}
}

const (
	krxCalendarFirstYear   = 2013
	krxCalendarLastYear    = 2030
	maxDaysPerMonth        = 31
	krxSubstituteFirstYear = 2014
)

type krxClosureCalendar [(krxCalendarLastYear - krxCalendarFirstYear + 1) * 12 * maxDaysPerMonth]bool

var krxClosures2013To2030 = buildKRXClosures2013To2030()

func krxCalendarIndex(d timeline.Date) int {
	return ((d.Year()-krxCalendarFirstYear)*12+int(d.Month())-1)*maxDaysPerMonth + d.Day() - 1
}

func (c *krxClosureCalendar) markClosed(d timeline.Date) {
	c[krxCalendarIndex(d)] = true
}

func (c *krxClosureCalendar) isClosed(d timeline.Date) bool {
	return c[krxCalendarIndex(d)]
}

func (c *krxClosureCalendar) markYearWeekends(year int) {
	first := timeline.MakeDate(year, time.January, 1)
	wd := first.Weekday()
	for cur := first; cur.Year() == year; cur = cur.AddDays(1) {
		if wd == time.Saturday || wd == time.Sunday {
			c.markClosed(cur)
		}
		wd = (wd + 1) % 7
	}
}

func ruleFromYear(year, cutover int) krxSubRule {
	if year >= cutover {
		return krxSubSatSunOrOverlap
	}
	return krxSubNone
}

func addHolidayEntry(byDate map[int][]krxSubRule, d timeline.Date, rule krxSubRule) {
	k := d.Int()
	byDate[k] = append(byDate[k], rule)
}

func collectKRXYearHolidays(anchor krxLunarAnchors, specials [20]int) map[int][]krxSubRule {
	y := anchor.year
	byDate := make(map[int][]krxSubRule, 24)
	addHolidayEntry(byDate, timeline.MakeDate(y, time.January, 1), krxSubNone)
	addHolidayEntry(byDate, timeline.MakeDate(y, time.March, 1), ruleFromYear(y, 2022))
	addHolidayEntry(byDate, timeline.MakeDate(y, time.May, 5), krxSubSatSunOrOverlap)
	addHolidayEntry(byDate, timeline.MakeDate(y, time.June, 6), krxSubNone)
	if y >= 2026 {
		addHolidayEntry(byDate, timeline.MakeDate(y, time.July, 17), krxSubSatSunOrOverlap)
	}
	augRule := ruleFromYear(y, 2021)
	addHolidayEntry(byDate, timeline.MakeDate(y, time.August, 15), augRule)
	addHolidayEntry(byDate, timeline.MakeDate(y, time.October, 3), augRule)
	addHolidayEntry(byDate, timeline.MakeDate(y, time.October, 9), augRule)
	mayRule := ruleFromYear(y, 2023)
	addHolidayEntry(byDate, timeline.MakeDate(y, time.December, 25), mayRule)
	addKRXLunarHolidays(byDate, anchor, mayRule)
	for _, sp := range specials {
		if sp/10000 == y {
			addHolidayEntry(byDate, timeline.MakeDate(y, time.Month((sp/100)%100), sp%100), krxSubNone)
		}
	}
	return byDate
}

func addKRXLunarHolidays(byDate map[int][]krxSubRule, anchor krxLunarAnchors, mayRule krxSubRule) {
	y := anchor.year
	seollal := timeline.MakeDate(y, anchor.seollalMonth, anchor.seollalDay)
	addHolidayEntry(byDate, seollal.AddDays(-1), krxSubSunOrOverlap)
	addHolidayEntry(byDate, seollal, krxSubSunOrOverlap)
	addHolidayEntry(byDate, seollal.AddDays(1), krxSubSunOrOverlap)
	addHolidayEntry(byDate, timeline.MakeDate(y, anchor.buddhaMonth, anchor.buddhaDay), mayRule)
	chuseok := timeline.MakeDate(y, anchor.chuseokMonth, anchor.chuseokDay)
	addHolidayEntry(byDate, chuseok.AddDays(-1), krxSubSunOrOverlap)
	addHolidayEntry(byDate, chuseok, krxSubSunOrOverlap)
	addHolidayEntry(byDate, chuseok.AddDays(1), krxSubSunOrOverlap)
}

func countSubRules(rules []krxSubRule, match func(krxSubRule) bool) int {
	n := 0
	for _, r := range rules {
		if match(r) {
			n++
		}
	}
	return n
}

func krxSubstituteCount(wd time.Weekday, rules []krxSubRule) int {
	switch wd {
	case time.Sunday:
		return countSubRules(rules, func(r krxSubRule) bool { return r != krxSubNone })
	case time.Saturday:
		overlap := len(rules) > 1
		return countSubRules(rules, func(r krxSubRule) bool {
			return r == krxSubSatSunOrOverlap || (overlap && r == krxSubSunOrOverlap)
		})
	default:
		if len(rules) <= 1 {
			return 0
		}
		elig := countSubRules(rules, func(r krxSubRule) bool { return r != krxSubNone })
		return min(len(rules)-1, elig)
	}
}

func (c *krxClosureCalendar) applySubstitutes(byDate map[int][]krxSubRule, yearPublicHoliday map[int]bool) {
	keys := make([]int, 0, len(byDate))
	for k := range byDate {
		keys = append(keys, k)
	}
	sort.Ints(keys)

	var pendingSubs []timeline.Date
	for _, k := range keys {
		d := timeline.MakeDate(k/10000, time.Month((k/100)%100), k%100)
		count := krxSubstituteCount(d.Weekday(), byDate[k])
		for range count {
			pendingSubs = append(pendingSubs, d)
		}
	}
	for _, d := range pendingSubs {
		cur := d.AddDays(1)
		for cur.Weekday() == time.Saturday || cur.Weekday() == time.Sunday || yearPublicHoliday[cur.Int()] {
			cur = cur.AddDays(1)
		}
		yearPublicHoliday[cur.Int()] = true
		c.markClosed(cur)
	}
}

func buildKRXClosures2013To2030() *krxClosureCalendar {
	closures := &krxClosureCalendar{}
	specials := krxSpecialClosures()
	for _, anchor := range krxLunarTable() {
		y := anchor.year
		closures.markYearWeekends(y)
		byDate := collectKRXYearHolidays(anchor, specials)
		yearPublicHoliday := make(map[int]bool, len(byDate)+8)
		for k := range byDate {
			yearPublicHoliday[k] = true
			closures.markClosed(timeline.MakeDate(k/10000, time.Month((k/100)%100), k%100))
		}
		if y >= krxSubstituteFirstYear {
			closures.applySubstitutes(byDate, yearPublicHoliday)
		}
		closures.markClosed(timeline.MakeDate(y, time.May, 1))
		ye := timeline.MakeDate(y, time.December, 31)
		for closures.isClosed(ye) {
			ye = ye.AddDays(-1)
		}
		closures.markClosed(ye)
	}
	return closures
}
