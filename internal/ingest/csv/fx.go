package csv

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

const (
	MaxCSVBytes       int64 = 64 << 20
	microsPerSec      int64 = 1_000_000
	microsPerMilli    int64 = 1_000
	earliestEpochYear       = 1980
	firstRefusedYear        = 2100
)

var (
	ErrInvalidCSV       = errors.New("csv: invalid input")
	ErrResponseTooLarge = errors.New("csv: input exceeds size limit")
)

func readBoundedCSVText(r io.Reader, allowCP949 bool) (string, error) {
	if r == nil {
		return "", fmt.Errorf("%w: nil reader", ErrInvalidCSV)
	}
	raw, err := venuehttp.ReadBounded(r, MaxCSVBytes, ErrResponseTooLarge)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidCSV, err)
	}
	if bytes.Contains(raw, []byte{0}) {
		return "", fmt.Errorf("%w: NUL byte forbidden", ErrInvalidCSV)
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(raw) {
		return string(raw), nil
	}
	if !allowCP949 {
		return "", fmt.Errorf("%w: invalid UTF-8", ErrInvalidCSV)
	}
	return opendart.DecodeCP949(raw), nil
}

func NormalizeEpochMicros(raw int64) (int64, error) {
	unit := int64(1)
	switch {
	case raw < 100_000_000_000:
		unit = microsPerSec
	case raw < 100_000_000_000_000:
		unit = microsPerMilli
	}
	us, err := fixed.CheckedMulInt64(raw, unit)
	if err != nil {
		return 0, err
	}
	year := time.UnixMicro(us).UTC().Year()
	if year < earliestEpochYear || year >= firstRefusedYear {
		return 0, fmt.Errorf("%w: epoch outside %d..%d", timeline.ErrInvalidTimestamp, earliestEpochYear, firstRefusedYear-1)
	}
	return us, nil
}

func parseUTCEpochOrRFC3339(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("%w: empty timestamp", ErrInvalidCSV)
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		year := t.UTC().Year()
		if year < earliestEpochYear || year >= firstRefusedYear {
			return 0, fmt.Errorf("%w: timestamp outside %d..%d", timeline.ErrInvalidTimestamp, earliestEpochYear, firstRefusedYear-1)
		}
		return t.UnixMicro(), nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: invalid ts_utc %q", ErrInvalidCSV, raw)
	}
	if v < 100_000_000_000 {
		return 0, fmt.Errorf("%w: unix epoch %q must be milliseconds or microseconds", ErrInvalidCSV, raw)
	}
	return NormalizeEpochMicros(v)
}

func parseSignedDecimalStrict(raw string) (fixed.Int128, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, ", \t\r\n") {
		return fixed.Int128{}, fmt.Errorf("%w: invalid decimal %q", ErrInvalidCSV, raw)
	}
	v, err := fixed.ParseQuantize(s, fixed.Int128{}, fixed.RoundTrunc)
	if err != nil {
		return fixed.Int128{}, fmt.Errorf("%w: %w", ErrInvalidCSV, err)
	}
	return v, nil
}

func parseDecimalStrict(raw string) (fixed.Int128, error) {
	v, err := parseSignedDecimalStrict(raw)
	if err != nil {
		return fixed.Int128{}, err
	}
	if v.Sign() < 0 {
		return fixed.Int128{}, fmt.Errorf("%w: %w", ErrInvalidCSV, fixed.ErrNegative)
	}
	return v, nil
}

func parseRequiredHeader(header []string, req []string) (map[string]int, error) {
	cols := make(map[string]int, len(header))
	for i, h := range header {
		k := strings.ToLower(strings.TrimSpace(h))
		if _, dup := cols[k]; dup {
			return nil, fmt.Errorf("%w: duplicate column %q", ErrInvalidCSV, k)
		}
		cols[k] = i
	}
	for _, r := range req {
		if _, ok := cols[r]; !ok {
			return nil, fmt.Errorf("%w: missing column %q", ErrInvalidCSV, r)
		}
	}
	return cols, nil
}

func isValidAssetToken(s string) bool {
	if s == "" || len(s) > 16 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

type fxRow struct {
	tsUs int64
	key  uint32
	rate fixed.Int128
}

func parseFXRow(rec []string, cols map[string]int, interner spec.MutableInterner) (fxRow, error) {
	tsUs, err := parseUTCEpochOrRFC3339(rec[cols["ts_utc"]])
	if err != nil {
		return fxRow{}, err
	}
	from := strings.ToUpper(strings.TrimSpace(rec[cols["from_asset"]]))
	to := strings.ToUpper(strings.TrimSpace(rec[cols["to_asset"]]))
	if !isValidAssetToken(from) || !isValidAssetToken(to) || from == to {
		return fxRow{}, fmt.Errorf("%w: invalid fx pair %q/%q", ErrInvalidCSV, from, to)
	}
	rate, err := parseDecimalStrict(rec[cols["rate"]])
	if err != nil || rate.Sign() <= 0 {
		return fxRow{}, fmt.Errorf("%w: positive fx rate required", ErrInvalidCSV)
	}
	id := spec.InstrumentID{VenueID: spec.VenueIDFX, MarketType: spec.MarketFX, NativeSymbol: from + "/" + to}
	key := interner.Intern(id, spec.BoardFX)
	return fxRow{tsUs: tsUs, key: key, rate: rate}, nil
}

func LoadFXCSV(r io.Reader, interner spec.MutableInterner) ([]timeline.Fact, error) {
	if interner == nil {
		return nil, fmt.Errorf("%w: nil interner", ErrInvalidCSV)
	}
	text, err := readBoundedCSVText(r, false)
	if err != nil {
		return nil, err
	}
	cr := csv.NewReader(strings.NewReader(text))
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("%w: header: %w", ErrInvalidCSV, err)
	}
	cols, err := parseRequiredHeader(header, []string{"ts_utc", "from_asset", "to_asset", "rate"})
	if err != nil {
		return nil, err
	}
	rows, err := readFXRows(cr, len(header), cols, interner)
	if err != nil {
		return nil, err
	}
	return buildFXFacts(rows)
}

func readFXRows(cr *csv.Reader, nCols int, cols map[string]int, interner spec.MutableInterner) ([]fxRow, error) {
	var rows []fxRow
	for lineNo := 2; ; lineNo++ {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, lineNo, err)
		}
		if isBlankRecord(rec) {
			continue
		}
		if len(rec) != nCols {
			return nil, fmt.Errorf("%w: line %d: expected %d columns, got %d", ErrInvalidCSV, lineNo, nCols, len(rec))
		}
		row, err := parseFXRow(rec, cols, interner)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, lineNo, err)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no fx rows found", ErrInvalidCSV)
	}
	return rows, nil
}

func buildFXFacts(rows []fxRow) ([]timeline.Fact, error) {
	slices.SortStableFunc(rows, func(a, b fxRow) int {
		if a.tsUs != b.tsUs {
			if a.tsUs < b.tsUs {
				return -1
			}
			return 1
		}
		if a.key < b.key {
			return -1
		}
		if a.key > b.key {
			return 1
		}
		return 0
	})
	type dupKey struct {
		tsUs int64
		key  uint32
	}
	seen := make(map[dupKey]fixed.Int128, len(rows))
	out := make([]timeline.Fact, 0, len(rows))
	for _, r := range rows {
		dk := dupKey{tsUs: r.tsUs, key: r.key}
		if prev, ok := seen[dk]; ok {
			if prev != r.rate {
				return nil, fmt.Errorf("%w: conflicting duplicate fx rate at %d", ErrInvalidCSV, r.tsUs)
			}
			continue
		}
		seen[dk] = r.rate
		ts := timeline.Timestamps{SourceEvent: r.tsUs, SourceAvailable: r.tsUs, LocalReceived: r.tsUs, IngestSeq: uint64(len(out) + 1)}
		out = append(out, timeline.NewFXRateFact(ts, r.key, r.rate))
	}
	return out, nil
}
