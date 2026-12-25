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

type FundingLoadRequest struct {
	Instrument spec.InstrumentID
	Board      spec.Board
	Interner   spec.MutableInterner
}

type fundingCSVRow struct {
	tsUs int64
	rate fixed.Int128
}

func validateFundingRequest(req FundingLoadRequest) error {
	if req.Interner == nil {
		return fmt.Errorf("%w: nil interner", ErrInvalidCSV)
	}
	if err := req.Instrument.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidCSV, err)
	}
	if !req.Board.Valid() {
		return fmt.Errorf("%w: invalid board %q", ErrInvalidCSV, req.Board)
	}
	if req.Instrument.MarketType != spec.MarketPerp {
		return fmt.Errorf("%w: funding-csv requires perp market type, got %q", ErrInvalidCSV, req.Instrument.MarketType)
	}
	return nil
}

func parseFundingCSVRow(rec []string, cols map[string]int) (fundingCSVRow, error) {
	tsUs, err := parseUTCEpochOrRFC3339(rec[cols["ts_utc"]])
	if err != nil {
		return fundingCSVRow{}, err
	}
	rate, err := parseSignedDecimalStrict(rec[cols["rate"]])
	if err != nil {
		return fundingCSVRow{}, err
	}
	return fundingCSVRow{tsUs: tsUs, rate: rate}, nil
}

func readFundingCSVRows(cr *csv.Reader, nCols int, cols map[string]int) ([]fundingCSVRow, error) {
	var rows []fundingCSVRow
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
		row, err := parseFundingCSVRow(rec, cols)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, lineNo, err)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no funding rows found", ErrInvalidCSV)
	}
	return rows, nil
}

func buildFundingFacts(rows []fundingCSVRow, key uint32) ([]timeline.Fact, error) {
	slices.SortStableFunc(rows, func(a, b fundingCSVRow) int {
		return cmp.Compare(a.tsUs, b.tsUs)
	})
	seen := make(map[int64]fixed.Int128, len(rows))
	out := make([]timeline.Fact, 0, len(rows))
	for _, r := range rows {
		if prev, ok := seen[r.tsUs]; ok {
			if prev != r.rate {
				return nil, fmt.Errorf("%w: conflicting duplicate funding rate at %d", ErrInvalidCSV, r.tsUs)
			}
			continue
		}
		seen[r.tsUs] = r.rate
		ts := timeline.Timestamps{SourceEvent: r.tsUs, SourceAvailable: r.tsUs, LocalReceived: r.tsUs, IngestSeq: uint64(len(out) + 1)}
		out = append(out, timeline.NewFundingRateFact(ts, key, r.rate, fixed.Int128{}))
	}
	return out, nil
}

func LoadFundingCSV(r io.Reader, req FundingLoadRequest) ([]timeline.Fact, error) {
	if err := validateFundingRequest(req); err != nil {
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
	cols, err := parseRequiredHeader(header, []string{"ts_utc", "rate"})
	if err != nil {
		return nil, err
	}
	rows, err := readFundingCSVRows(cr, len(header), cols)
	if err != nil {
		return nil, err
	}
	key := req.Interner.Intern(req.Instrument, req.Board)
	return buildFundingFacts(rows, key)
}
