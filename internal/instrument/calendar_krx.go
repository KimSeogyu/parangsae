package instrument

import (
	"sort"
	"time"

	"parangsae/internal/timeline"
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

var krxLunarTable2015To2030 = [16]krxLunarAnchors{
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

var krxSpecialClosures2015To2030 = [19]int{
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

var krxClosures2015To2030 = buildKRXClosures2015To2030()

func markYearWeekends(closures map[int]bool, year int) {
	for cur := timeline.MakeDate(year, time.January, 1); cur.Year() == year; cur = cur.AddDays(1) {
		wd := cur.Weekday()
		if wd == time.Saturday || wd == time.Sunday {
			closures[cur.Int()] = true
		}
	}
}

func ruleFromYear(year, cutover int) krxSubRule {
	if year >= cutover {
		return krxSubSatSunOrOverlap
	}
	return krxSubNone
}

func collectKRXYearHolidays(anchor krxLunarAnchors) map[int][]krxSubRule {
	y := anchor.year
	byDate := make(map[int][]krxSubRule, 24)
	addHoliday := func(d timeline.Date, rule krxSubRule) {
		k := d.Int()
		byDate[k] = append(byDate[k], rule)
	}

	addHoliday(timeline.MakeDate(y, time.January, 1), krxSubNone)
	addHoliday(timeline.MakeDate(y, time.March, 1), ruleFromYear(y, 2022))
	addHoliday(timeline.MakeDate(y, time.May, 5), krxSubSatSunOrOverlap)
	addHoliday(timeline.MakeDate(y, time.June, 6), krxSubNone)
	if y >= 2026 {
		addHoliday(timeline.MakeDate(y, time.July, 17), krxSubSatSunOrOverlap)
	}

	augRule := ruleFromYear(y, 2021)
	addHoliday(timeline.MakeDate(y, time.August, 15), augRule)
	addHoliday(timeline.MakeDate(y, time.October, 3), augRule)
	addHoliday(timeline.MakeDate(y, time.October, 9), augRule)

	mayRule := ruleFromYear(y, 2023)
	addHoliday(timeline.MakeDate(y, time.December, 25), mayRule)

	seollal := timeline.MakeDate(y, anchor.seollalMonth, anchor.seollalDay)
	addHoliday(seollal.AddDays(-1), krxSubSunOrOverlap)
	addHoliday(seollal, krxSubSunOrOverlap)
	addHoliday(seollal.AddDays(1), krxSubSunOrOverlap)

	addHoliday(timeline.MakeDate(y, anchor.buddhaMonth, anchor.buddhaDay), mayRule)

	chuseok := timeline.MakeDate(y, anchor.chuseokMonth, anchor.chuseokDay)
	addHoliday(chuseok.AddDays(-1), krxSubSunOrOverlap)
	addHoliday(chuseok, krxSubSunOrOverlap)
	addHoliday(chuseok.AddDays(1), krxSubSunOrOverlap)

	for _, sp := range krxSpecialClosures2015To2030 {
		if sp/10000 == y {
			addHoliday(timeline.MakeDate(y, time.Month((sp/100)%100), sp%100), krxSubNone)
		}
	}
	return byDate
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

func applyKRXSubstitutes(byDate map[int][]krxSubRule, yearPublicHoliday, closures map[int]bool) {
	keys := make([]int, 0, len(byDate))
	for k := range byDate {
		keys = append(keys, k)
	}
	sort.Ints(keys)

	var pendingSubs []timeline.Date
	for _, k := range keys {
		d := timeline.MakeDate(k/10000, time.Month((k/100)%100), k%100)
		count := krxSubstituteCount(d.Weekday(), byDate[k])
		for i := 0; i < count; i++ {
			pendingSubs = append(pendingSubs, d)
		}
	}
	for _, d := range pendingSubs {
		cur := d.AddDays(1)
		for cur.Weekday() == time.Saturday || cur.Weekday() == time.Sunday || yearPublicHoliday[cur.Int()] {
			cur = cur.AddDays(1)
		}
		yearPublicHoliday[cur.Int()] = true
		closures[cur.Int()] = true
	}
}

func buildKRXClosures2015To2030() map[int]bool {
	closures := make(map[int]bool, 2048)
	for _, anchor := range krxLunarTable2015To2030 {
		y := anchor.year
		markYearWeekends(closures, y)
		byDate := collectKRXYearHolidays(anchor)
		yearPublicHoliday := make(map[int]bool, len(byDate)+8)
		for k := range byDate {
			yearPublicHoliday[k] = true
			closures[k] = true
		}
		applyKRXSubstitutes(byDate, yearPublicHoliday, closures)
		closures[timeline.MakeDate(y, time.May, 1).Int()] = true
		ye := timeline.MakeDate(y, time.December, 31)
		for closures[ye.Int()] {
			ye = ye.AddDays(-1)
		}
		closures[ye.Int()] = true
	}
	return closures
}

func IsKRXTradingDay(d timeline.Date) bool {
	if d.IsZero() {
		return false
	}
	y := d.Year()
	if y >= 2015 && y <= 2030 {
		return !krxClosures2015To2030[d.Int()]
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
