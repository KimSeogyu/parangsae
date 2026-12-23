package instrument

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestKRXWeekdayClosuresOf2013And2014MatchTheSessionsKODEX200Traded(t *testing.T) {
	want := []string{
		"2013-01-01",
		"2013-02-11",
		"2013-03-01",
		"2013-05-01",
		"2013-05-17",
		"2013-06-06",
		"2013-08-15",
		"2013-09-18",
		"2013-09-19",
		"2013-09-20",
		"2013-10-03",
		"2013-10-09",
		"2013-12-25",
		"2013-12-31",
		"2014-01-01",
		"2014-01-30",
		"2014-01-31",
		"2014-05-01",
		"2014-05-05",
		"2014-05-06",
		"2014-06-04",
		"2014-06-06",
		"2014-08-15",
		"2014-09-08",
		"2014-09-09",
		"2014-09-10",
		"2014-10-03",
		"2014-10-09",
		"2014-12-25",
		"2014-12-31",
	}
	var got []string
	for d := timeline.MakeDate(2013, time.January, 1); d.Year() <= 2014; d = d.AddDays(1) {
		wd := d.Weekday()
		if wd != time.Saturday && wd != time.Sunday && !IsKRXTradingDay(d) {
			got = append(got, d.ISO())
		}
	}
	if len(got) != len(want) {
		t.Fatalf("weekday closures of 2013-2014: got %d %v, want %d %v", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("closure %d: got %s, want %s", i, got[i], want[i])
		}
	}
	if settle := AddKRXTradingDays(timeline.MakeDate(2013, time.February, 8), 2); settle.ISO() != "2013-02-13" {
		t.Fatalf("a trade on 2013-02-08 settles over the Lunar New Year on 2013-02-13, got %s", settle.ISO())
	}
}
