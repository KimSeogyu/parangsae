package data

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intinst "github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/timeline"
)

const (
	microsPerSec    int64 = 1_000_000
	microsPerMilli  int64 = 1_000
	microsPerMinute       = timeline.UtcMicros(60 * microsPerSec)
	microsPerDay          = 24 * 60 * microsPerMinute

	earliestEpochYear = 1980
	firstRefusedYear  = 2100

	usOpenAfterMidnight = 9*time.Hour + 30*time.Minute
	usClockChangeHour   = 2 * time.Hour
)

var (
	errImplausibleEpoch = fmt.Errorf("%w: epoch outside the years %d to %d", timeline.ErrInvalidTimestamp, earliestEpochYear, firstRefusedYear-1)
	errTooLate          = fmt.Errorf("%w: no time after the year %d is read", timeline.ErrInvalidTimestamp, firstRefusedYear-1)
	errMissingClock     = errors.New("a date without a time of day does not place a tick, quote or book record")
)

type rowStamp struct {
	written  timeline.Date
	dateOnly bool
	us       timeline.UtcMicros
}

func parseRowStamp(raw string, market instrument.Market) (rowStamp, error) {
	stamp, err := readRowStamp(strings.TrimSpace(raw), market)
	if err != nil {
		return rowStamp{}, err
	}
	if stamp.written.Year() >= firstRefusedYear {
		return rowStamp{}, fmt.Errorf("%w: %q", errTooLate, raw)
	}
	return stamp, nil
}

func readRowStamp(s string, market instrument.Market) (rowStamp, error) {
	if s == "" {
		return rowStamp{}, timeline.ErrInvalidDate
	}
	if dt, ok := tryParseSessionDate(s); ok {
		return rowStamp{written: dt, dateOnly: true}, nil
	}
	if epoch, err := strconv.ParseInt(s, 10, 64); err == nil {
		us, err := normalizeEpochMicros(epoch)
		if err != nil {
			return rowStamp{}, err
		}
		return rowStamp{written: dateOf(time.UnixMicro(int64(us)).UTC()), us: us}, nil
	}
	return parseFormattedStamp(s, market)
}

func parseInstant(raw string, market instrument.Market) (timeline.UtcMicros, error) {
	stamp, err := parseRowStamp(raw, market)
	if err != nil {
		return 0, err
	}
	if stamp.dateOnly {
		return 0, fmt.Errorf("%w: %q", errMissingClock, raw)
	}
	return stamp.us, nil
}

func parseFormattedStamp(s string, market instrument.Market) (rowStamp, error) {
	spaced := strings.Replace(s, "T", " ", 1)
	if t, err := time.Parse("2006-01-02 15:04:05Z07:00", spaced); err == nil {
		return rowStamp{written: dateOf(t), us: timeline.UtcMicros(t.UnixMicro())}, nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
		wall, err := time.Parse(layout, spaced)
		if err != nil {
			continue
		}
		us, err := marketInstant(wall, market)
		return rowStamp{written: dateOf(wall), us: us}, err
	}
	return rowStamp{}, fmt.Errorf("%w: %q", timeline.ErrInvalidDate, s)
}

func tryParseSessionDate(s string) (timeline.Date, bool) {
	if dt, err := timeline.ParseDate(s); err == nil {
		return dt, true
	}
	norm := strings.NewReplacer("/", "-", ".", "-").Replace(s)
	if dt, err := timeline.ParseDate(norm); err == nil {
		return dt, true
	}
	return timeline.Date{}, false
}

func dateOf(t time.Time) timeline.Date {
	return timeline.MakeDate(t.Year(), t.Month(), t.Day())
}

func normalizeEpochMicros(raw int64) (timeline.UtcMicros, error) {
	unit := int64(1)
	switch {
	case raw < 100_000_000_000:
		unit = microsPerSec
	case raw < 100_000_000_000_000:
		unit = microsPerMilli
	}
	us, err := fixed.CheckedMul(raw, unit)
	if err != nil {
		return 0, err
	}
	return timeline.UtcMicros(us), requirePlausibleEpoch(timeline.UtcMicros(us))
}

func requirePlausibleEpoch(us timeline.UtcMicros) error {
	if year := time.UnixMicro(int64(us)).UTC().Year(); year < earliestEpochYear || year >= firstRefusedYear {
		return errImplausibleEpoch
	}
	return nil
}

func marketInstant(wall time.Time, market instrument.Market) (timeline.UtcMicros, error) {
	day := dateOf(wall)
	switch {
	case instrument.IsKRXExchangeMarket(market):
		return day.KSTDayStartMicros() + timeline.UtcMicros(wall.Sub(day.TimeUTC()).Microseconds()), nil
	case isCryptoMarket(market):
		return timeline.UtcMicros(wall.UnixMicro()), nil
	case market == instrument.MarketUS:
		return newYorkInstant(wall, day)
	default:
		return 0, fmt.Errorf("%w: a time without a zone needs a market", instrument.ErrInvalidMarket)
	}
}

func newYorkInstant(wall time.Time, day timeline.Date) (timeline.UtcMicros, error) {
	before, after := newYorkBehindUTC(day.AddDays(-1)), newYorkBehindUTC(day)
	change := day.TimeUTC().Add(usClockChangeHour + before)
	early, late := wall.Add(before), wall.Add(after)
	inEarly, inLate := early.Before(change), !late.Before(change)
	switch {
	case inEarly == inLate:
		return 0, fmt.Errorf("%w: New York skips or repeats %s; write the offset", timeline.ErrInvalidTimestamp, wall.Format(time.DateTime))
	case inEarly:
		return timeline.UtcMicros(early.UnixMicro()), nil
	default:
		return timeline.UtcMicros(late.UnixMicro()), nil
	}
}

func newYorkBehindUTC(day timeline.Date) time.Duration {
	open := time.UnixMicro(int64(day.USMarketOpenMicros()))
	return open.Sub(day.TimeUTC()) - usOpenAfterMidnight
}

func isCryptoMarket(m instrument.Market) bool {
	return m == instrument.MarketCryptoSpot || m == instrument.MarketCryptoPerp
}

func isLocalMidnight(us timeline.UtcMicros, market instrument.Market) bool {
	start, err := marketInstant(intinst.DateAt(us, market).TimeUTC(), market)
	return err == nil && start == us
}
