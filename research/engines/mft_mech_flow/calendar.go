package mft_mech_flow

import (
	"fmt"
	"time"
)

var ScheduledFOMCDates = []string{
	"2014-01-29", "2014-03-19", "2014-04-30", "2014-06-18",
	"2014-07-30", "2014-09-17", "2014-10-29", "2014-12-17",
	"2015-01-28", "2015-03-18", "2015-04-29", "2015-06-17",
	"2015-07-29", "2015-09-17", "2015-10-28", "2015-12-16",
	"2016-01-27", "2016-03-16", "2016-04-27", "2016-06-15",
	"2016-07-27", "2016-09-21", "2016-11-02", "2016-12-14",
	"2017-02-01", "2017-03-15", "2017-05-03", "2017-06-14",
	"2017-07-26", "2017-09-20", "2017-11-01", "2017-12-13",
	"2018-01-31", "2018-03-21", "2018-05-02", "2018-06-13",
	"2018-08-01", "2018-09-26", "2018-11-08", "2018-12-19",
	"2019-01-30", "2019-03-20", "2019-05-01", "2019-06-19",
	"2019-07-31", "2019-09-18", "2019-10-30", "2019-12-11",
	"2020-01-29", "2020-03-18", "2020-04-29", "2020-06-10",
	"2020-07-29", "2020-09-16", "2020-11-05", "2020-12-16",
	"2021-01-27", "2021-03-17", "2021-04-28", "2021-06-16",
	"2021-07-28", "2021-09-22", "2021-11-03", "2021-12-15",
	"2022-01-26", "2022-03-16", "2022-05-04", "2022-06-15",
	"2022-07-27", "2022-09-21", "2022-11-02", "2022-12-14",
	"2023-02-01", "2023-03-22", "2023-05-03", "2023-06-14",
	"2023-07-26", "2023-09-20", "2023-11-01", "2023-12-13",
	"2024-01-31", "2024-03-20", "2024-05-01", "2024-06-12",
	"2024-07-31", "2024-09-18", "2024-11-07", "2024-12-18",
}

func BuildCalendarInfo(dates []string) (CalendarInfo, error) {
	n := len(dates)
	cal := CalendarInfo{
		Year:             make([]int, n),
		Month:            make([]int, n),
		TDFromMonthStart: make([]int, n),
		TDToMonthEnd:     make([]int, n),
		PrevMonthEndIdx:  make([]int, n),
		IsFOMC:           make([]bool, n),
		IsOpExActive:     make([]bool, n),
	}

	dateToIdx := make(map[string]int, n)
	parsed := make([]time.Time, n)
	for i, ds := range dates {
		tm, err := time.Parse("2006-01-02", ds)
		if err != nil {
			return cal, fmt.Errorf("parse date %s: %w", ds, err)
		}
		parsed[i] = tm
		cal.Year[i] = tm.Year()
		cal.Month[i] = int(tm.Month())
		dateToIdx[ds] = i
	}

	prevEnd := -1
	start := 0
	for start < n {
		end := start
		for end+1 < n && cal.Year[end+1] == cal.Year[start] && cal.Month[end+1] == cal.Month[start] {
			end++
		}
		for i := start; i <= end; i++ {
			cal.TDFromMonthStart[i] = i - start + 1
			cal.TDToMonthEnd[i] = end - i
			cal.PrevMonthEndIdx[i] = prevEnd
		}
		prevEnd = end
		start = end + 1
	}

	for _, fd := range ScheduledFOMCDates {
		idx, ok := dateToIdx[fd]
		if !ok {
			return cal, fmt.Errorf("scheduled FOMC date %s missing from trading calendar", fd)
		}
		cal.IsFOMC[idx] = true
	}

	firstYear := cal.Year[0]
	lastYear := cal.Year[n-1]
	for y := firstYear; y <= lastYear; y++ {
		for m := 1; m <= 12; m++ {
			var fri3 time.Time
			for d := 15; d <= 21; d++ {
				cand := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
				if cand.Weekday() == time.Friday {
					fri3 = cand
					break
				}
			}
			mon := fri3.AddDate(0, 0, -4)
			firstIdx := -1
			expIdx := -1
			for i := 0; i < n; i++ {
				if !parsed[i].Before(mon) && !parsed[i].After(fri3) {
					if firstIdx == -1 {
						firstIdx = i
					}
					expIdx = i
				}
			}
			if firstIdx >= 0 && expIdx > firstIdx {
				for i := firstIdx; i < expIdx; i++ {
					cal.IsOpExActive[i] = true
				}
			}
		}
	}

	return cal, nil
}
