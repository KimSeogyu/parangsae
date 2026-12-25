package csv

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type universeStatusRow struct {
	tsUs   int64
	key    uint32
	status uint8
}

func parseUniverseStatusCode(raw string) (uint8, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "listed":
		return timeline.UniverseListed, nil
	case "halted":
		return timeline.UniverseHalted, nil
	case "delisted":
		return timeline.UniverseDelisted, nil
	default:
		return 0, fmt.Errorf("%w: invalid universe status %q", ErrInvalidCSV, raw)
	}
}

func parseUniverseStatusRow(rec []string, cols map[string]int, interner spec.MutableInterner) (universeStatusRow, error) {
	tsUs, err := parseUTCEpochOrRFC3339(rec[cols["ts_utc"]])
	if err != nil {
		return universeStatusRow{}, err
	}
	venue := spec.VenueID(strings.TrimSpace(rec[cols["venue"]]))
	mkt := spec.MarketType(strings.ToLower(strings.TrimSpace(rec[cols["market_type"]])))
	board := spec.Board(strings.TrimSpace(rec[cols["board"]]))
	sym := strings.TrimSpace(rec[cols["native_symbol"]])
	if !board.Valid() {
		return universeStatusRow{}, fmt.Errorf("%w: invalid board %q", ErrInvalidCSV, board)
	}
	id := spec.InstrumentID{VenueID: venue, MarketType: mkt, NativeSymbol: sym}
	if err := id.Validate(); err != nil {
		return universeStatusRow{}, fmt.Errorf("%w: %w", ErrInvalidCSV, err)
	}
	st, err := parseUniverseStatusCode(rec[cols["status"]])
	if err != nil {
		return universeStatusRow{}, err
	}
	key := interner.Intern(id, board)
	return universeStatusRow{tsUs: tsUs, key: key, status: st}, nil
}

func readUniverseStatusRows(cr *csv.Reader, nCols int, cols map[string]int, interner spec.MutableInterner) ([]universeStatusRow, error) {
	var rows []universeStatusRow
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
		row, err := parseUniverseStatusRow(rec, cols, interner)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, lineNo, err)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no universe status rows found", ErrInvalidCSV)
	}
	return rows, nil
}

func buildUniverseStatusFacts(rows []universeStatusRow) ([]timeline.Fact, error) {
	slices.SortStableFunc(rows, func(a, b universeStatusRow) int {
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
	seen := make(map[dupKey]uint8, len(rows))
	out := make([]timeline.Fact, 0, len(rows))
	for _, r := range rows {
		dk := dupKey{tsUs: r.tsUs, key: r.key}
		if prev, ok := seen[dk]; ok {
			if prev != r.status {
				return nil, fmt.Errorf("%w: conflicting duplicate universe status at %d", ErrInvalidCSV, r.tsUs)
			}
			continue
		}
		seen[dk] = r.status
		ts := timeline.Timestamps{SourceEvent: r.tsUs, SourceAvailable: r.tsUs, LocalReceived: r.tsUs, IngestSeq: uint64(len(out) + 1)}
		out = append(out, timeline.NewUniverseStatusFact(ts, r.key, r.status))
	}
	return out, nil
}

func LoadUniverseStatusCSV(r io.Reader, interner spec.MutableInterner) ([]timeline.Fact, error) {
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
	req := []string{"ts_utc", "venue", "market_type", "board", "native_symbol", "status"}
	cols, err := parseRequiredHeader(header, req)
	if err != nil {
		return nil, err
	}
	rows, err := readUniverseStatusRows(cr, len(header), cols, interner)
	if err != nil {
		return nil, err
	}
	return buildUniverseStatusFacts(rows)
}
