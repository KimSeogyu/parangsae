package csv

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	microsPerMinute    int64 = 60 * microsPerSec
	microsPerDay       int64 = 24 * 60 * microsPerMinute
	supportedIntervals       = "1m, 5m, 15m, 1h or 1d"
)

type stampedBar struct {
	stamp rowStamp
	bar   timeline.BarPayload
}

type parsedBarRow struct {
	eventUs int64
	availUs int64
	stampUs int64
	startUs int64
	bar     timeline.BarPayload
}

type symbolSpacing struct {
	symbol    string
	least     int64
	common    int64
	leastDays int64
}

func intervalSpan(interval string) (int64, bool) {
	switch interval {
	case "1d":
		return microsPerDay, true
	case "1m":
		return microsPerMinute, true
	case "5m":
		return 5 * microsPerMinute, true
	case "15m":
		return 15 * microsPerMinute, true
	case "1h":
		return 60 * microsPerMinute, true
	default:
		return 0, false
	}
}

func intervalOfSpan(span int64) (string, bool) {
	for _, iv := range []string{"1d", "1m", "5m", "15m", "1h"} {
		if s, _ := intervalSpan(iv); s == span {
			return iv, true
		}
	}
	return "", false
}

func placeBars(rows []stampedBar, opts barLoadOpts) ([]parsedBarRow, string, error) {
	interval, err := resolveInterval(rows, opts)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrInvalidCSV, err)
	}
	span, _ := intervalSpan(interval)
	out := make([]parsedBarRow, len(rows))
	for i, row := range rows {
		if interval == "1d" {
			out[i], err = placeDailyBar(row, opts.cal)
		} else {
			out[i] = placeIntradayBar(row, span, opts.cal)
		}
		if err != nil {
			return nil, "", fmt.Errorf("%w: %w", ErrInvalidCSV, err)
		}
	}
	return out, interval, nil
}

func resolveInterval(rows []stampedBar, opts barLoadOpts) (string, error) {
	plain := 0
	for _, row := range rows {
		if row.stamp.dateOnly {
			plain++
		}
	}
	if opts.interval != "" {
		return opts.interval, checkDeclaredInterval(rows, opts, plain)
	}
	if plain == len(rows) {
		return "1d", nil
	}
	if plain > 0 {
		return "", fmt.Errorf("%d of %d rows have a date without a time; use one form or declare the interval", plain, len(rows))
	}
	return inferInterval(measureSpacing(rows, opts.cal))
}

func checkDeclaredInterval(rows []stampedBar, opts barLoadOpts, plain int) error {
	span, ok := intervalSpan(opts.interval)
	if !ok {
		return fmt.Errorf("unknown bar interval %q; the intervals are %s", opts.interval, supportedIntervals)
	}
	if opts.interval == "1d" {
		return nil
	}
	if plain > 0 {
		return fmt.Errorf("%d rows have a date without a time, which cannot start an intraday bar", plain)
	}
	for _, s := range measureSpacing(rows, opts.cal) {
		if s.least > 0 && s.least < span {
			return fmt.Errorf("%s has bars %s apart, which overlap at the declared interval of %s", s.symbol, time.Duration(s.least)*time.Microsecond, time.Duration(span)*time.Microsecond)
		}
	}
	return nil
}

func measureSpacing(rows []stampedBar, cal spec.Calendar) []symbolSpacing {
	sorted := slices.Clone(rows)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].bar.Symbol != sorted[j].bar.Symbol {
			return sorted[i].bar.Symbol < sorted[j].bar.Symbol
		}
		return sorted[i].stamp.us < sorted[j].stamp.us
	})
	var out []symbolSpacing
	for i, row := range sorted {
		if i == 0 || sorted[i-1].bar.Symbol != row.bar.Symbol {
			out = append(out, symbolSpacing{symbol: row.bar.Symbol})
			continue
		}
		out[len(out)-1].add(sorted[i-1].stamp.us, row.stamp.us, cal)
	}
	return out
}

func (s *symbolSpacing) add(prev, next int64, cal spec.Calendar) {
	gap := next - prev
	if gap == 0 {
		return
	}
	days := cal.TradingDateAt(next).DaysSince(cal.TradingDateAt(prev))
	if s.least == 0 {
		s.least, s.common, s.leastDays = gap, gap, days
		return
	}
	s.least, s.leastDays = min(s.least, gap), min(s.leastDays, days)
	for gap > 0 {
		s.common, gap = gap, s.common%gap
	}
}

func inferInterval(spacings []symbolSpacing) (string, error) {
	var found string
	for i, s := range spacings {
		iv, err := s.interval()
		if err != nil {
			return "", err
		}
		if i > 0 && iv != found {
			return "", fmt.Errorf("%s and %s have different bar spacing; declare the interval", spacings[0].symbol, s.symbol)
		}
		found = iv
	}
	return found, nil
}

func (s symbolSpacing) interval() (string, error) {
	const longestIntraday = 60 * microsPerMinute
	if s.least == 0 {
		return "", fmt.Errorf("one timed bar of %s does not show its interval; declare the interval or write the date without a time", s.symbol)
	}
	if s.least > longestIntraday && s.leastDays == 1 {
		return "1d", nil
	}
	iv, ok := intervalOfSpan(s.least)
	if !ok {
		return "", fmt.Errorf("bars of %s are at least %s apart; the intervals are %s, so declare the interval if bars are missing", s.symbol, time.Duration(s.least)*time.Microsecond, supportedIntervals)
	}
	if s.common != s.least {
		return "", fmt.Errorf("bars of %s are unevenly spaced; declare the interval", s.symbol)
	}
	return iv, nil
}

func placeIntradayBar(row stampedBar, span int64, cal spec.Calendar) parsedBarRow {
	last := row.stamp.us + span - 1
	row.bar.Date = cal.TradingDateAt(last)
	return parsedBarRow{eventUs: row.stamp.us, availUs: last, startUs: row.stamp.us, bar: row.bar}
}

func placeDailyBar(row stampedBar, cal spec.Calendar) (parsedBarRow, error) {
	row.bar.Date = row.stamp.written
	if !row.stamp.dateOnly {
		row.bar.Date = cal.TradingDateAt(row.stamp.us)
		if !isDailyStamp(row.stamp, row.bar.Date, cal) {
			return parsedBarRow{}, fmt.Errorf("daily bar of %s stamped %s names no session; write the date without a time",
				row.bar.Symbol, time.UnixMicro(row.stamp.us).UTC().Format(time.RFC3339))
		}
	}
	closeUs := cal.SessionCloseMicros(row.bar.Date)
	avail := max(closeUs, row.stamp.us)
	return parsedBarRow{eventUs: avail, availUs: avail, stampUs: row.stamp.us, bar: row.bar}, nil
}

func isDailyStamp(stamp rowStamp, day timeline.Date, cal spec.Calendar) bool {
	if stamp.us == cal.DayStartMicros(day) {
		return true
	}
	open := cal.SessionOpenMicros(day)
	lastMinute := cal.SessionCloseMicros(day) - microsPerMinute
	return stamp.written == day && (stamp.us == open || stamp.us >= lastMinute)
}

type sessionCloses struct {
	day    timeline.Date
	prior  fixed.Int128
	latest fixed.Int128
}

func (c *sessionCloses) before(bar timeline.BarPayload) fixed.Int128 {
	if bar.Date != c.day {
		c.day, c.prior = bar.Date, c.latest
	}
	if !bar.Close.IsZero() {
		c.latest = bar.Close
	}
	return c.prior
}

func rowsToBarFacts(rows []parsedBarRow, opts barLoadOpts) ([]timeline.Fact, error) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].availUs != rows[j].availUs {
			return rows[i].availUs < rows[j].availUs
		}
		return rows[i].bar.Symbol < rows[j].bar.Symbol
	})
	type barKey struct {
		symbol  string
		day     timeline.Date
		startUs int64
	}
	first := make(map[barKey]parsedBarRow, len(rows))
	closes := make(map[string]*sessionCloses)
	out := make([]timeline.Fact, 0, len(rows))
	for _, r := range rows {
		k := barKey{symbol: r.bar.Symbol, day: r.bar.Date, startUs: r.startUs}
		if prev, ok := first[k]; ok {
			if prev != r {
				return nil, fmt.Errorf("%w: conflicting duplicate bar for %s on %s", ErrInvalidCSV, r.bar.Symbol, r.bar.Date.ISO())
			}
			continue
		}
		first[k] = r
		sc := closes[r.bar.Symbol]
		if sc == nil {
			sc = &sessionCloses{}
			closes[r.bar.Symbol] = sc
		}
		prior := sc.before(r.bar)
		if r.bar.PrevClose.IsZero() {
			r.bar.PrevClose = prior
		}
		id := spec.InstrumentID{VenueID: opts.venue, MarketType: opts.market, NativeSymbol: r.bar.Symbol}
		key := opts.interner.Intern(id, opts.board)
		ts := timeline.Timestamps{SourceEvent: r.eventUs, SourceAvailable: r.availUs, LocalReceived: r.availUs, IngestSeq: uint64(len(out) + 1)}
		out = append(out, timeline.NewBarFact(ts, key, r.bar))
	}
	return out, nil
}
