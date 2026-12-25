package csv

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	usOpenAfterMid    = 9*time.Hour + 30*time.Minute
	usClockChangeHour = 2 * time.Hour
)

type rowStamp struct {
	written  timeline.Date
	dateOnly bool
	us       int64
}

func parseRowStamp(raw string, cal spec.Calendar) (rowStamp, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return rowStamp{}, timeline.ErrInvalidDate
	}
	if dt, ok := tryParseSessionDate(s); ok {
		if dt.Year() >= firstRefusedYear {
			return rowStamp{}, fmt.Errorf("%w: %q", timeline.ErrInvalidTimestamp, raw)
		}
		return rowStamp{written: dt, dateOnly: true}, nil
	}
	if epoch, err := strconv.ParseInt(s, 10, 64); err == nil {
		us, err := NormalizeEpochMicros(epoch)
		if err != nil {
			return rowStamp{}, err
		}
		return rowStamp{written: dateOf(time.UnixMicro(us).UTC()), us: us}, nil
	}
	return parseFormattedStamp(s, cal)
}

func tryParseSessionDate(s string) (timeline.Date, bool) {
	if dt, err := timeline.ParseDate(s); err == nil {
		return dt, true
	}
	if dt, err := timeline.ParseDate(strings.NewReplacer("/", "-", ".", "-").Replace(s)); err == nil {
		return dt, true
	}
	return timeline.Date{}, false
}

func parseFormattedStamp(s string, cal spec.Calendar) (rowStamp, error) {
	spaced := strings.Replace(s, "T", " ", 1)
	if t, err := time.Parse("2006-01-02 15:04:05Z07:00", spaced); err == nil {
		if t.UTC().Year() >= firstRefusedYear {
			return rowStamp{}, fmt.Errorf("%w: %q", timeline.ErrInvalidTimestamp, s)
		}
		return rowStamp{written: dateOf(t), us: t.UnixMicro()}, nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
		wall, err := time.Parse(layout, spaced)
		if err != nil {
			continue
		}
		if wall.Year() >= firstRefusedYear {
			return rowStamp{}, fmt.Errorf("%w: %q", timeline.ErrInvalidTimestamp, s)
		}
		us, err := calendarWallInstant(wall, cal)
		return rowStamp{written: dateOf(wall), us: us}, err
	}
	return rowStamp{}, fmt.Errorf("%w: %q", timeline.ErrInvalidDate, s)
}

func dateOf(t time.Time) timeline.Date {
	return timeline.MakeDate(t.Year(), t.Month(), t.Day())
}

func calendarWallInstant(wall time.Time, cal spec.Calendar) (int64, error) {
	day := dateOf(wall)
	switch cal.Name() {
	case "KRX":
		return cal.DayStartMicros(day) + wall.Sub(day.TimeUTC()).Microseconds(), nil
	case "24x7":
		return wall.UnixMicro(), nil
	case "NYSE":
		return newYorkInstant(wall, day, cal)
	default:
		return 0, fmt.Errorf("%w: unsupported calendar %q", ErrInvalidCSV, cal.Name())
	}
}

func newYorkInstant(wall time.Time, day timeline.Date, cal spec.Calendar) (int64, error) {
	behind := func(d timeline.Date) time.Duration {
		return time.UnixMicro(cal.SessionOpenMicros(d)).Sub(d.TimeUTC()) - usOpenAfterMid
	}
	before, after := behind(day.AddDays(-1)), behind(day)
	change := day.TimeUTC().Add(usClockChangeHour + before)
	early, late := wall.Add(before), wall.Add(after)
	inEarly, inLate := early.Before(change), !late.Before(change)
	if inEarly == inLate {
		return 0, fmt.Errorf("%w: New York skips or repeats %s; write the offset", timeline.ErrInvalidTimestamp, wall.Format(time.DateTime))
	}
	if inEarly {
		return early.UnixMicro(), nil
	}
	return late.UnixMicro(), nil
}
