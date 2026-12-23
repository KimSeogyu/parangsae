package series

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func splitDecimalDigits(s, raw string) (string, int8, error) {
	wholePart, fracPart, hasDot := strings.Cut(s, ".")
	if strings.Contains(fracPart, ".") || wholePart == "" {
		return "", 0, fmt.Errorf("%w: invalid decimal %q", pit.ErrInvalidMetricValue, raw)
	}
	if hasDot && len(fracPart) == 0 {
		return "", 0, fmt.Errorf("%w: trailing dot in %q", pit.ErrInvalidMetricValue, raw)
	}
	if len(fracPart) > int(-pit.MinMetricScaleExp) {
		return "", 0, fmt.Errorf("%w: exceeds 8 fractional digits in %q", pit.ErrInvalidMetricValue, raw)
	}
	digits := wholePart + fracPart
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return "", 0, fmt.Errorf("%w: non-digit in %q", pit.ErrInvalidMetricValue, raw)
		}
	}
	return digits, int8(-len(fracPart)), nil
}

func ParseDecimalMetric(raw string) (int64, int8, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, 0, fmt.Errorf("%w: empty value", pit.ErrInvalidMetricValue)
	}
	if strings.ContainsAny(s, "eE, \t\r\n") {
		return 0, 0, fmt.Errorf("%w: invalid decimal %q", pit.ErrInvalidMetricValue, raw)
	}
	neg := strings.HasPrefix(s, "-")
	if neg || strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if s == "" {
		return 0, 0, fmt.Errorf("%w: invalid decimal %q", pit.ErrInvalidMetricValue, raw)
	}
	digits, exp, err := splitDecimalDigits(s, raw)
	if err != nil {
		return 0, 0, err
	}
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return 0, 0, nil
	}
	mag, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || mag < 0 || mag == math.MinInt64 {
		return 0, 0, fmt.Errorf("%w: overflow parsing %q", pit.ErrInvalidMetricValue, raw)
	}
	if neg {
		mag = -mag
	}
	return pit.CanonicalMetricValue(mag, exp)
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

type seriesDupKey struct {
	date   int
	series string
	symbol string
	revID  string
}

func readBoundedCSV(r io.Reader) ([]byte, error) {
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
	return bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}), nil
}

func parseHeaderColumns(header []string) (map[string]int, error) {
	colIdx := make(map[string]int, len(header))
	for i, h := range header {
		k := strings.ToLower(strings.TrimSpace(h))
		if _, dup := colIdx[k]; dup {
			return nil, fmt.Errorf("series csv: duplicate column %q", k)
		}
		colIdx[k] = i
	}
	for _, req := range []string{"date", "series", "unit", "value", "available_ts"} {
		if _, ok := colIdx[req]; !ok {
			return nil, fmt.Errorf("series csv: missing required column %q", req)
		}
	}
	return colIdx, nil
}

func csvCell(row []string, colIdx map[string]int, name string) string {
	i, ok := colIdx[name]
	if !ok || i >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[i])
}

func parseCSVRow(row []string, colIdx map[string]int, lineNo int) (pit.SeriesRecord, error) {
	dt, err := timeline.ParseDate(csvCell(row, colIdx, "date"))
	if err != nil {
		return pit.SeriesRecord{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
	}
	seriesName := csvCell(row, colIdx, "series")
	sym := csvCell(row, colIdx, "symbol")
	if requiresKRXSymbol(seriesName) {
		if err := opendart.ValidateKRXSymbol(sym); err != nil {
			return pit.SeriesRecord{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
		}
	}
	unit := pit.MetricUnit(strings.ToUpper(csvCell(row, colIdx, "unit")))
	if err := validateSeriesUnit(seriesName, unit); err != nil {
		return pit.SeriesRecord{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
	}
	val, exp, err := ParseDecimalMetric(csvCell(row, colIdx, "value"))
	if err != nil {
		return pit.SeriesRecord{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
	}
	av, err := parseAvailableTs(csvCell(row, colIdx, "available_ts"))
	if err != nil {
		return pit.SeriesRecord{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
	}
	if av.Micros() < dt.KSTDayStartMicros() {
		return pit.SeriesRecord{}, fmt.Errorf("series csv line %d: available_ts precedes date %s", lineNo, dt.ISO())
	}
	rec, err := pit.ValidateSeriesRecord(pit.SeriesRecord{
		Date:        dt,
		Series:      seriesName,
		Symbol:      sym,
		Unit:        unit,
		Value:       val,
		ScaleExp:    exp,
		RevisionID:  csvCell(row, colIdx, "revision_id"),
		AvailableTs: av,
	})
	if err != nil {
		return pit.SeriesRecord{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
	}
	return rec, nil
}

func sameSeriesRecord(a, b pit.SeriesRecord) bool {
	return a.Value == b.Value && a.ScaleExp == b.ScaleExp && a.Unit == b.Unit && a.AvailableTs == b.AvailableTs
}

func isBlankCSVRow(row []string) bool {
	return len(row) == 0 || (len(row) == 1 && strings.TrimSpace(row[0]) == "")
}

func recordUniqueSeries(seen map[seriesDupKey]pit.SeriesRecord, rec pit.SeriesRecord, lineNo int) (bool, error) {
	dk := seriesDupKey{date: rec.Date.Int(), series: rec.Series, symbol: rec.Symbol, revID: rec.RevisionID}
	if prev, dup := seen[dk]; dup {
		if !sameSeriesRecord(prev, rec) {
			return false, fmt.Errorf("series csv line %d: conflicting duplicate (%s,%s,%s,%s)", lineNo, rec.Date.ISO(), rec.Series, rec.Symbol, rec.RevisionID)
		}
		return false, nil
	}
	seen[dk] = rec
	return true, nil
}

type csvRowParser struct {
	headerLen int
	colIdx    map[string]int
	seen      map[seriesDupKey]pit.SeriesRecord
}

func (p *csvRowParser) processRow(row []string, lineNo int) (pit.SeriesRecord, bool, error) {
	if isBlankCSVRow(row) {
		return pit.SeriesRecord{}, false, nil
	}
	if len(row) != p.headerLen {
		return pit.SeriesRecord{}, false, fmt.Errorf("series csv line %d: expected %d fields, got %d", lineNo, p.headerLen, len(row))
	}
	rec, err := parseCSVRow(row, p.colIdx, lineNo)
	if err != nil {
		return pit.SeriesRecord{}, false, err
	}
	added, err := recordUniqueSeries(p.seen, rec, lineNo)
	return rec, added, err
}

func ParseCSV(r io.Reader) ([]pit.SeriesRecord, error) {
	raw, err := readBoundedCSV(r)
	if err != nil {
		return nil, err
	}
	cr := csv.NewReader(bytes.NewReader(raw))
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("series csv header: %w", err)
	}
	colIdx, err := parseHeaderColumns(header)
	if err != nil {
		return nil, err
	}
	p := &csvRowParser{
		headerLen: len(header),
		colIdx:    colIdx,
		seen:      make(map[seriesDupKey]pit.SeriesRecord),
	}
	var out []pit.SeriesRecord
	for lineNo := 2; ; lineNo++ {
		row, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("series csv line %d: %w", lineNo, err)
		}
		rec, added, err := p.processRow(row, lineNo)
		if err != nil {
			return nil, err
		}
		if added {
			out = append(out, rec)
		}
	}
}

func LoadCSVFile(path string) ([]pit.SeriesRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return ParseCSV(f)
}

var _ = fixed.Scale
