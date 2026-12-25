package csv

import (
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type MarkIndexLoadRequest struct {
	Instrument spec.InstrumentID
	Board      spec.Board
	Interner   spec.MutableInterner
}

type markIndexRow struct {
	tsUs     int64
	mark     fixed.Int128
	index    fixed.Int128
	refClose fixed.Int128
}

func validateMarkIndexRequest(req MarkIndexLoadRequest) error {
	if req.Interner == nil {
		return fmt.Errorf("%w: nil interner", ErrInvalidCSV)
	}
	if err := req.Instrument.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidCSV, err)
	}
	if !req.Board.Valid() {
		return fmt.Errorf("%w: invalid board %q", ErrInvalidCSV, req.Board)
	}
	return nil
}

func parseOptionalNonNegativeDecimal(raw string) (fixed.Int128, error) {
	if strings.TrimSpace(raw) == "" {
		return fixed.Int128{}, nil
	}
	return parseDecimalStrict(raw)
}

func parseMarkIndexRow(rec []string, cols map[string]int) (markIndexRow, error) {
	tsUs, err := parseUTCEpochOrRFC3339(rec[cols["ts_utc"]])
	if err != nil {
		return markIndexRow{}, err
	}
	mark, err := parseDecimalStrict(rec[cols["mark"]])
	if err != nil || mark.Sign() <= 0 {
		return markIndexRow{}, fmt.Errorf("%w: positive mark price required", ErrInvalidCSV)
	}
	idxPx, err := parseDecimalStrict(rec[cols["index"]])
	if err != nil || idxPx.Sign() <= 0 {
		return markIndexRow{}, fmt.Errorf("%w: positive index price required", ErrInvalidCSV)
	}
	refClose, err := parseOptionalNonNegativeDecimal(rec[cols["underlying_ref_close"]])
	if err != nil {
		return markIndexRow{}, err
	}
	return markIndexRow{tsUs: tsUs, mark: mark, index: idxPx, refClose: refClose}, nil
}

func readMarkIndexRows(cr *csv.Reader, nCols int, cols map[string]int) ([]markIndexRow, error) {
	var rows []markIndexRow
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
		row, err := parseMarkIndexRow(rec, cols)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, lineNo, err)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no mark-index rows found", ErrInvalidCSV)
	}
	return rows, nil
}

func buildMarkIndexFacts(rows []markIndexRow, key uint32) ([]timeline.Fact, error) {
	slices.SortStableFunc(rows, func(a, b markIndexRow) int {
		return cmp.Compare(a.tsUs, b.tsUs)
	})
	seen := make(map[int64]markIndexRow, len(rows))
	out := make([]timeline.Fact, 0, len(rows))
	for _, r := range rows {
		if prev, ok := seen[r.tsUs]; ok {
			if prev != r {
				return nil, fmt.Errorf("%w: conflicting duplicate mark-index row at %d", ErrInvalidCSV, r.tsUs)
			}
			continue
		}
		seen[r.tsUs] = r
		ts := timeline.Timestamps{SourceEvent: r.tsUs, SourceAvailable: r.tsUs, LocalReceived: r.tsUs, IngestSeq: uint64(len(out) + 1)}
		payload := timeline.MarkIndexPayload{Mark: r.mark, Index: r.index, UnderlyingRefClose: r.refClose}
		out = append(out, timeline.NewMarkIndexFact(ts, key, payload))
	}
	return out, nil
}

func LoadMarkIndexCSV(r io.Reader, req MarkIndexLoadRequest) ([]timeline.Fact, error) {
	if err := validateMarkIndexRequest(req); err != nil {
		return nil, err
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
	cols, err := parseRequiredHeader(header, []string{"ts_utc", "mark", "index", "underlying_ref_close"})
	if err != nil {
		return nil, err
	}
	rows, err := readMarkIndexRows(cr, len(header), cols)
	if err != nil {
		return nil, err
	}
	key := req.Interner.Intern(req.Instrument, req.Board)
	return buildMarkIndexFacts(rows, key)
}
