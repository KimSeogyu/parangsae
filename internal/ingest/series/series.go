package series

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

func ParseDecimalMetric(raw string) (int64, int8, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, 0, fmt.Errorf("%w: empty value", pit.ErrInvalidMetricValue)
	}
	if strings.ContainsAny(s, "eE, \t\r\n") {
		return 0, 0, fmt.Errorf("%w: invalid decimal %q", pit.ErrInvalidMetricValue, raw)
	}
	neg := false
	if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	} else if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if s == "" {
		return 0, 0, fmt.Errorf("%w: invalid decimal %q", pit.ErrInvalidMetricValue, raw)
	}
	wholePart, fracPart, hasDot := strings.Cut(s, ".")
	if strings.Contains(fracPart, ".") || wholePart == "" {
		return 0, 0, fmt.Errorf("%w: invalid decimal %q", pit.ErrInvalidMetricValue, raw)
	}
	if hasDot && len(fracPart) == 0 {
		return 0, 0, fmt.Errorf("%w: trailing dot in %q", pit.ErrInvalidMetricValue, raw)
	}
	if len(fracPart) > int(-pit.MinMetricScaleExp) {
		return 0, 0, fmt.Errorf("%w: exceeds 8 fractional digits in %q", pit.ErrInvalidMetricValue, raw)
	}
	digits := wholePart + fracPart
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, 0, fmt.Errorf("%w: non-digit in %q", pit.ErrInvalidMetricValue, raw)
		}
	}
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return 0, 0, nil
	}
	mag, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || mag < 0 || mag == math.MinInt64 {
		return 0, 0, fmt.Errorf("%w: overflow parsing %q", pit.ErrInvalidMetricValue, raw)
	}
	val := mag
	if neg {
		val = -mag
	}
	exp := int8(-len(fracPart))
	return pit.CanonicalMetricValue(val, exp)
}

func parseAvailableTs(raw string) (timeline.AvailableTs, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return timeline.AvailableTs{}, fmt.Errorf("series: available_ts required")
	}
	if us, err := strconv.ParseInt(s, 10, 64); err == nil {
		if us < 1_000_000_000_000 {
			return timeline.AvailableTs{}, fmt.Errorf("series: available_ts %q must be unix microseconds or RFC3339", raw)
		}
		return timeline.NewAvailableTs(timeline.UtcMicros(us)), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return timeline.NewAvailableTs(timeline.UtcMicros(t.UnixMicro())), nil
	}
	return timeline.AvailableTs{}, fmt.Errorf("series: invalid available_ts %q", raw)
}

const MaxCSVBytes int64 = 64 << 20

func requiresKRXSymbol(seriesName string) bool {
	return strings.HasPrefix(seriesName, "FLOW_") ||
		strings.HasPrefix(seriesName, "CREDIT_") ||
		strings.HasPrefix(seriesName, "SHORT_") ||
		strings.HasPrefix(seriesName, "LENDING_")
}

func validateSeriesUnit(seriesName string, unit pit.MetricUnit) error {
	upper := strings.ToUpper(strings.TrimSpace(seriesName))
	var want pit.MetricUnit
	switch {
	case strings.HasSuffix(upper, "_KRW"):
		want = pit.UnitKRW
	case strings.HasSuffix(upper, "_USD"):
		want = pit.UnitUSD
	case strings.HasSuffix(upper, "_SHARES"):
		want = pit.UnitShares
	case strings.HasSuffix(upper, "_BPS"):
		want = pit.UnitBps
	case strings.HasSuffix(upper, "_RATIO"):
		want = pit.UnitRatio
	case strings.HasSuffix(upper, "_INDEX"):
		want = pit.UnitIndex
	case strings.HasSuffix(upper, "_COUNT"):
		want = pit.UnitCount
	default:
		return nil
	}
	if unit != want {
		return fmt.Errorf("%w: series %q requires unit %s, got %s", pit.ErrInvalidMetricUnit, seriesName, want, unit)
	}
	return nil
}

func ParseCSV(r io.Reader) ([]pit.SeriesRecord, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxCSVBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > MaxCSVBytes {
		return nil, fmt.Errorf("series csv: input exceeds %d bytes", MaxCSVBytes)
	}
	if bytes.Contains(raw, []byte{0}) {
		return nil, fmt.Errorf("series csv: NUL byte forbidden")
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	cr := csv.NewReader(bytes.NewReader(raw))
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("series csv header: %w", err)
	}
	colIdx := make(map[string]int, len(header))
	for i, h := range header {
		k := strings.ToLower(strings.TrimSpace(h))
		if _, dup := colIdx[k]; dup {
			return nil, fmt.Errorf("series csv: duplicate column %q", k)
		}
		colIdx[k] = i
	}
	required := []string{"date", "series", "unit", "value", "available_ts"}
	for _, req := range required {
		if _, ok := colIdx[req]; !ok {
			return nil, fmt.Errorf("series csv: missing required column %q", req)
		}
	}
	get := func(row []string, name string) string {
		i, ok := colIdx[name]
		if !ok || i >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[i])
	}
	type seriesDupKey struct {
		date   int
		series string
		symbol string
		revID  string
	}
	seenRows := make(map[seriesDupKey]pit.SeriesRecord)
	var out []pit.SeriesRecord
	lineNo := 1
	for {
		row, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("series csv line %d: %w", lineNo+1, err)
		}
		lineNo++
		if len(row) == 0 || (len(row) == 1 && strings.TrimSpace(row[0]) == "") {
			continue
		}
		if len(row) != len(header) {
			return nil, fmt.Errorf("series csv line %d: expected %d fields, got %d", lineNo, len(header), len(row))
		}
		dt, err := timeline.ParseDate(get(row, "date"))
		if err != nil {
			return nil, fmt.Errorf("series csv line %d: %w", lineNo, err)
		}
		seriesName := get(row, "series")
		sym := get(row, "symbol")
		if requiresKRXSymbol(seriesName) {
			if err := opendart.ValidateKRXSymbol(sym); err != nil {
				return nil, fmt.Errorf("series csv line %d: %w", lineNo, err)
			}
		}
		unit := pit.MetricUnit(strings.ToUpper(get(row, "unit")))
		if err := validateSeriesUnit(seriesName, unit); err != nil {
			return nil, fmt.Errorf("series csv line %d: %w", lineNo, err)
		}
		val, exp, err := ParseDecimalMetric(get(row, "value"))
		if err != nil {
			return nil, fmt.Errorf("series csv line %d: %w", lineNo, err)
		}
		av, err := parseAvailableTs(get(row, "available_ts"))
		if err != nil {
			return nil, fmt.Errorf("series csv line %d: %w", lineNo, err)
		}
		if av.Micros() < dt.KSTDayStartMicros() {
			return nil, fmt.Errorf("series csv line %d: available_ts precedes date %s", lineNo, dt.ISO())
		}
		rec, err := pit.ValidateSeriesRecord(pit.SeriesRecord{
			Date:        dt,
			Series:      seriesName,
			Symbol:      sym,
			Unit:        unit,
			Value:       val,
			ScaleExp:    exp,
			RevisionID:  get(row, "revision_id"),
			AvailableTs: av,
		})
		if err != nil {
			return nil, fmt.Errorf("series csv line %d: %w", lineNo, err)
		}
		dk := seriesDupKey{date: rec.Date.Int(), series: rec.Series, symbol: rec.Symbol, revID: rec.RevisionID}
		if prev, dup := seenRows[dk]; dup {
			if prev.Value != rec.Value || prev.ScaleExp != rec.ScaleExp || prev.Unit != rec.Unit || prev.AvailableTs != rec.AvailableTs {
				return nil, fmt.Errorf("series csv line %d: conflicting duplicate (%s,%s,%s,%s)", lineNo, rec.Date.ISO(), rec.Series, rec.Symbol, rec.RevisionID)
			}
			continue
		}
		seenRows[dk] = rec
		out = append(out, rec)
	}
	return out, nil
}

func LoadCSVFile(path string) ([]pit.SeriesRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseCSV(f)
}

var _ = fixed.Scale
