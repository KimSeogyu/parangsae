package data

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/KimSeogyu/parangsae/instrument"
	intinst "github.com/KimSeogyu/parangsae/internal/instrument"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

const supportedIntervals = "1 day, 1, 5, 15 or 60 minutes"

type stampedBar struct {
	stamp rowStamp
	bar   intpit.MarketBar
}

type symbolSpacing struct {
	symbol    string
	least     timeline.UtcMicros
	common    timeline.UtcMicros
	leastDays int64
	sharesDay bool
}

// CSVOption changes how LoadOHLCVCSV and LoadYahooCSV read a file.
type CSVOption func(*csvLoadOpts)

// WithInterval declares the bar interval of a CSV file instead of deriving it from the spacing of the rows.
func WithInterval(interval instrument.BarInterval) CSVOption {
	return func(o *csvLoadOpts) { o.interval, o.intervalDeclared = interval, true }
}

func newCSVLoadOpts(market instrument.Market, opts []CSVOption) csvLoadOpts {
	o := csvLoadOpts{market: market}
	for _, apply := range opts {
		apply(&o)
	}
	return o
}

func intervalSpan(interval instrument.BarInterval) (timeline.UtcMicros, bool) {
	switch interval {
	case instrument.Interval1D:
		return microsPerDay, true
	case instrument.Interval1M:
		return microsPerMinute, true
	case instrument.Interval5M:
		return 5 * microsPerMinute, true
	case instrument.Interval15M:
		return 15 * microsPerMinute, true
	case instrument.Interval60M:
		return 60 * microsPerMinute, true
	default:
		return 0, false
	}
}

func intervalOfSpan(span timeline.UtcMicros) (instrument.BarInterval, bool) {
	for _, interval := range []instrument.BarInterval{
		instrument.Interval1D, instrument.Interval1M, instrument.Interval5M, instrument.Interval15M, instrument.Interval60M,
	} {
		if s, _ := intervalSpan(interval); s == span {
			return interval, true
		}
	}
	return 0, false
}

func placeBars(rows []stampedBar, opts csvLoadOpts) ([]parsedBarRow, error) {
	interval, err := resolveInterval(rows, opts)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidCSV, err)
	}
	place := placeIntradayBar
	if interval == instrument.Interval1D {
		place = placeDailyBar
	}
	out := make([]parsedBarRow, len(rows))
	for i, row := range rows {
		row.bar.Interval = interval
		if out[i], err = place(row); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidCSV, err)
		}
	}
	return out, nil
}

func resolveInterval(rows []stampedBar, opts csvLoadOpts) (instrument.BarInterval, error) {
	plain := 0
	for _, row := range rows {
		if row.stamp.dateOnly {
			plain++
		}
	}
	if opts.intervalDeclared {
		return opts.interval, checkDeclaredInterval(rows, opts, plain)
	}
	if plain == len(rows) {
		return instrument.Interval1D, nil
	}
	if plain > 0 {
		return 0, fmt.Errorf("%d of %d rows have a date without a time; use one form or declare the interval", plain, len(rows))
	}
	return inferInterval(measureSpacing(rows, opts.market))
}

func checkDeclaredInterval(rows []stampedBar, opts csvLoadOpts, plain int) error {
	span, ok := intervalSpan(opts.interval)
	if !ok {
		return fmt.Errorf("unknown bar interval %d; the intervals are %s", opts.interval, supportedIntervals)
	}
	if opts.interval == instrument.Interval1D {
		return nil
	}
	if plain > 0 {
		return fmt.Errorf("%d rows have a date without a time, which cannot start an intraday bar", plain)
	}
	for _, s := range measureSpacing(rows, opts.market) {
		if s.least > 0 && s.least < span {
			return fmt.Errorf("%s has bars %s apart, which overlap at the declared interval of %s", s.symbol, durationOf(s.least), durationOf(span))
		}
	}
	return nil
}

func measureSpacing(rows []stampedBar, market instrument.Market) []symbolSpacing {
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
		out[len(out)-1].add(sorted[i-1].stamp.us, row.stamp.us, market)
	}
	return out
}

func (s *symbolSpacing) add(prev, next timeline.UtcMicros, market instrument.Market) {
	gap := next - prev
	if gap == 0 {
		return
	}
	days := intinst.DateAt(next, market).DaysSince(intinst.DateAt(prev, market))
	s.sharesDay = s.sharesDay || days == 0
	if s.least == 0 {
		s.least, s.common, s.leastDays = gap, gap, days
		return
	}
	s.least, s.leastDays = min(s.least, gap), min(s.leastDays, days)
	for gap > 0 {
		s.common, gap = gap, s.common%gap
	}
}

func inferInterval(spacings []symbolSpacing) (instrument.BarInterval, error) {
	var found instrument.BarInterval
	for i, s := range spacings {
		interval, err := s.interval()
		if err != nil {
			return 0, err
		}
		if i > 0 && interval != found {
			return 0, fmt.Errorf("%s and %s have different bar spacing; declare the interval", spacings[0].symbol, s.symbol)
		}
		found = interval
	}
	return found, nil
}

func (s symbolSpacing) interval() (instrument.BarInterval, error) {
	const longestIntraday = 60 * microsPerMinute
	if s.least == 0 {
		return 0, fmt.Errorf("one timed bar of %s does not show its interval; declare the interval or write the date without a time", s.symbol)
	}
	if s.least > longestIntraday && !s.sharesDay && s.leastDays == 1 {
		return instrument.Interval1D, nil
	}
	interval, ok := intervalOfSpan(s.least)
	if !ok {
		return 0, fmt.Errorf("bars of %s are at least %s apart; the intervals are %s, so declare the interval if bars are missing", s.symbol, durationOf(s.least), supportedIntervals)
	}
	if s.common != s.least {
		return 0, fmt.Errorf("bars of %s are unevenly spaced; declare the interval", s.symbol)
	}
	return interval, nil
}

func durationOf(us timeline.UtcMicros) time.Duration {
	return time.Duration(us) * time.Microsecond
}

func placeIntradayBar(row stampedBar) (parsedBarRow, error) {
	span, _ := intervalSpan(row.bar.Interval)
	last := row.stamp.us + span - 1
	row.bar.BarStartUs = row.stamp.us
	row.bar.Date = intinst.DateAt(last, row.bar.Market)
	return parsedBarRow{ts: last, bar: row.bar}, nil
}

func placeDailyBar(row stampedBar) (parsedBarRow, error) {
	market := row.bar.Market
	row.bar.Date = row.stamp.written
	if !row.stamp.dateOnly {
		row.bar.Date = intinst.DateAt(row.stamp.us, market)
		if !isDailyStamp(row.stamp, row.bar.Date, market) {
			return parsedBarRow{}, fmt.Errorf("daily bar of %s stamped %s names no session; write the date without a time",
				row.bar.Symbol, time.UnixMicro(int64(row.stamp.us)).UTC().Format(time.RFC3339))
		}
	}
	closeUs := instrument.DailyBarCloseMicros(row.bar.Date, market)
	return parsedBarRow{ts: max(closeUs, row.stamp.us), bar: row.bar}, nil
}

func isDailyStamp(stamp rowStamp, day timeline.Date, market instrument.Market) bool {
	if isLocalMidnight(stamp.us, market) {
		return true
	}
	earliest := day.KSTMarketOpenMicros()
	switch {
	case market == instrument.MarketUS:
		earliest = day.USMarketOpenMicros()
	case isCryptoMarket(market):
		earliest = instrument.DailyBarCloseMicros(day, market) + 1 - microsPerMinute
	}
	return stamp.written == day && stamp.us >= earliest
}
