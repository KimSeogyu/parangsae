package series

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	MaxCSVBytes        int64 = 64 << 20
	maxSeriesFracDigit int   = 12
)

func validateDecimalSyntax(s, raw string) error {
	wholePart, fracPart, hasDot := strings.Cut(s, ".")
	if strings.Contains(fracPart, ".") || wholePart == "" {
		return fmt.Errorf("%w: invalid decimal %q", timeline.ErrInvalidSeriesPayload, raw)
	}
	if hasDot && len(fracPart) == 0 {
		return fmt.Errorf("%w: trailing dot in %q", timeline.ErrInvalidSeriesPayload, raw)
	}
	if len(fracPart) > maxSeriesFracDigit {
		return fmt.Errorf("%w: exceeds %d fractional digits in %q", fixed.ErrPrecisionLoss, maxSeriesFracDigit, raw)
	}
	digits := wholePart + fracPart
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return fmt.Errorf("%w: non-digit in %q", timeline.ErrInvalidSeriesPayload, raw)
		}
	}
	return nil
}

func ParseDecimalMetric(raw string) (fixed.Int128, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fixed.Int128{}, fmt.Errorf("%w: empty value", timeline.ErrInvalidSeriesPayload)
	}
	if strings.ContainsAny(s, "eE, \t\r\n") {
		return fixed.Int128{}, fmt.Errorf("%w: invalid decimal %q", timeline.ErrInvalidSeriesPayload, raw)
	}
	neg := strings.HasPrefix(s, "-")
	body := s
	if neg || strings.HasPrefix(s, "+") {
		body = s[1:]
	}
	if body == "" {
		return fixed.Int128{}, fmt.Errorf("%w: invalid decimal %q", timeline.ErrInvalidSeriesPayload, raw)
	}
	if err := validateDecimalSyntax(body, raw); err != nil {
		return fixed.Int128{}, err
	}
	if neg {
		return fixed.ParseInt128("-" + body)
	}
	return fixed.ParseInt128(body)
}

func parseAvailableTs(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("series: available_ts required")
	}
	if us, err := strconv.ParseInt(s, 10, 64); err == nil {
		if us < 1_000_000_000_000 {
			return 0, fmt.Errorf("series: available_ts %q must be unix microseconds or RFC3339", raw)
		}
		return us, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UnixMicro(), nil
	}
	return 0, fmt.Errorf("series: invalid available_ts %q", raw)
}

func requiresKRXSymbol(seriesName string) bool {
	return strings.HasPrefix(seriesName, "FLOW_") ||
		strings.HasPrefix(seriesName, "CREDIT_") ||
		strings.HasPrefix(seriesName, "SHORT_") ||
		strings.HasPrefix(seriesName, "LENDING_")
}

func validateSeriesUnit(seriesName string, unit timeline.MetricUnit) error {
	upper := strings.ToUpper(strings.TrimSpace(seriesName))
	var want timeline.MetricUnit
	switch {
	case strings.HasSuffix(upper, "_KRW"):
		want = timeline.UnitKRW
	case strings.HasSuffix(upper, "_USD"):
		want = timeline.UnitUSD
	case strings.HasSuffix(upper, "_SHARES"):
		want = timeline.UnitSHARES
	case strings.HasSuffix(upper, "_BPS"):
		want = timeline.UnitBPS
	case strings.HasSuffix(upper, "_RATIO"):
		want = timeline.UnitRATIO
	case strings.HasSuffix(upper, "_INDEX"):
		want = timeline.UnitINDEX
	case strings.HasSuffix(upper, "_COUNT"):
		want = timeline.UnitCOUNT
	default:
		return nil
	}
	if unit != want {
		return fmt.Errorf("%w: series %q requires unit %s, got %s", timeline.ErrInvalidMetricUnit, seriesName, want, unit)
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

func parseCSVRow(row []string, colIdx map[string]int, lineNo int, krxCal spec.Calendar) (timeline.SeriesPayload, error) {
	dt, err := timeline.ParseDate(csvCell(row, colIdx, "date"))
	if err != nil {
		return timeline.SeriesPayload{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
	}
	seriesName := csvCell(row, colIdx, "series")
	sym := csvCell(row, colIdx, "symbol")
	if requiresKRXSymbol(seriesName) {
		if err := opendart.ValidateKRXSymbol(sym); err != nil {
			return timeline.SeriesPayload{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
		}
	}
	unit, err := timeline.ParseMetricUnit(csvCell(row, colIdx, "unit"))
	if err != nil {
		return timeline.SeriesPayload{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
	}
	if err := validateSeriesUnit(seriesName, unit); err != nil {
		return timeline.SeriesPayload{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
	}
	val, err := ParseDecimalMetric(csvCell(row, colIdx, "value"))
	if err != nil {
		return timeline.SeriesPayload{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
	}
	av, err := parseAvailableTs(csvCell(row, colIdx, "available_ts"))
	if err != nil {
		return timeline.SeriesPayload{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
	}
	if av < krxCal.DayStartMicros(dt) {
		return timeline.SeriesPayload{}, fmt.Errorf("series csv line %d: available_ts precedes date %s", lineNo, dt.ISO())
	}
	rec := timeline.SeriesPayload{
		Date:        dt,
		Series:      seriesName,
		Symbol:      sym,
		Unit:        unit,
		Value:       val,
		RevisionID:  csvCell(row, colIdx, "revision_id"),
		AvailableTs: av,
	}
	if err := timeline.ValidateSeriesPayload(rec); err != nil {
		return timeline.SeriesPayload{}, fmt.Errorf("series csv line %d: %w", lineNo, err)
	}
	return rec, nil
}

func sameSeriesPayload(a, b timeline.SeriesPayload) bool {
	return a.Value == b.Value && a.Unit == b.Unit && a.AvailableTs == b.AvailableTs
}

func isBlankCSVRow(row []string) bool {
	return len(row) == 0 || (len(row) == 1 && strings.TrimSpace(row[0]) == "")
}

func recordUniqueSeries(seen map[seriesDupKey]timeline.SeriesPayload, rec timeline.SeriesPayload, lineNo int) (bool, error) {
	dk := seriesDupKey{date: rec.Date.Int(), series: rec.Series, symbol: rec.Symbol, revID: rec.RevisionID}
	if prev, dup := seen[dk]; dup {
		if !sameSeriesPayload(prev, rec) {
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
	seen      map[seriesDupKey]timeline.SeriesPayload
	krxCal    spec.Calendar
}

func (p *csvRowParser) processRow(row []string, lineNo int) (timeline.SeriesPayload, bool, error) {
	if isBlankCSVRow(row) {
		return timeline.SeriesPayload{}, false, nil
	}
	if len(row) != p.headerLen {
		return timeline.SeriesPayload{}, false, fmt.Errorf("series csv line %d: expected %d fields, got %d", lineNo, p.headerLen, len(row))
	}
	rec, err := parseCSVRow(row, p.colIdx, lineNo, p.krxCal)
	if err != nil {
		return timeline.SeriesPayload{}, false, err
	}
	added, err := recordUniqueSeries(p.seen, rec, lineNo)
	return rec, added, err
}

func ParseCSV(r io.Reader) ([]timeline.SeriesPayload, error) {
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
	krxCal, err := spec.CalendarByName("KRX")
	if err != nil {
		return nil, err
	}
	p := &csvRowParser{
		headerLen: len(header),
		colIdx:    colIdx,
		seen:      make(map[seriesDupKey]timeline.SeriesPayload),
		krxCal:    krxCal,
	}
	var out []timeline.SeriesPayload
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

func LoadCSVFile(path string) ([]timeline.SeriesPayload, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return ParseCSV(f)
}
