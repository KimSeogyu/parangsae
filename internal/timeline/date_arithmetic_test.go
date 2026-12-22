package timeline

import (
	"fmt"
	"testing"
	"time"
)

func dateOfTime(t time.Time) Date {
	return Date{year: t.Year(), month: t.Month(), day: t.Day()}
}

func TestDateArithmeticFollowsTheProlepticCalendar(t *testing.T) {
	for start := time.Date(2019, time.December, 1, 0, 0, 0, 0, time.UTC); start.Year() < 2025; start = start.AddDate(0, 0, 1) {
		d := dateOfTime(start)
		for _, n := range []int{-400, -366, -365, -31, -30, -29, -28, -2, -1, 0, 1, 2, 27, 28, 29, 30, 31, 365, 366, 400} {
			if got, want := d.AddDays(n), dateOfTime(start.AddDate(0, 0, n)); got != want {
				t.Fatalf("%s + %d days = %s, want %s", d.ISO(), n, got.ISO(), want.ISO())
			}
		}
	}
	for month := time.Month(-2); month <= 15; month++ {
		for day := -3; day <= 40; day++ {
			if got, want := MakeDate(2024, month, day), dateOfTime(time.Date(2024, month, day, 0, 0, 0, 0, time.UTC)); got != want {
				t.Fatalf("MakeDate(2024, %d, %d) = %s, want %s", month, day, got.ISO(), want.ISO())
			}
		}
	}
	for _, d := range []Date{{}, MakeDate(1, time.January, 9), MakeDate(987, time.December, 31), MakeDate(2024, time.October, 10), MakeDate(12345, time.March, 4), MakeDate(-7, time.March, 4)} {
		if got, want := d.ISO(), fmt.Sprintf("%04d-%02d-%02d", d.year, int(d.month), d.day); got != want {
			t.Fatalf("ISO = %q, want %q", got, want)
		}
	}
	var zero Date
	if got, want := zero.AddDays(5), dateOfTime(time.Date(0, 0, 5, 0, 0, 0, 0, time.UTC)); got != want {
		t.Fatalf("zero date + 5 days = %s, want %s", got.ISO(), want.ISO())
	}
}
