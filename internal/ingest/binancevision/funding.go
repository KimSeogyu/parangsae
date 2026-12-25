package binancevision

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	ingestcsv "github.com/KimSeogyu/parangsae/internal/ingest/csv"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

func readBinanceCSVText(r io.Reader) (string, error) {
	if r == nil {
		return "", fmt.Errorf("%w: nil reader", ErrInvalidBinanceCSV)
	}
	raw, err := venuehttp.ReadBounded(r, ingestcsv.MaxCSVBytes, ErrInvalidBinanceCSV)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidBinanceCSV, err)
	}
	if bytes.Contains(raw, []byte{0}) {
		return "", fmt.Errorf("%w: NUL byte forbidden", ErrInvalidBinanceCSV)
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(raw) {
		return "", fmt.Errorf("%w: invalid UTF-8", ErrInvalidBinanceCSV)
	}
	return string(raw), nil
}

func parseEpochCell(raw string) (int64, error) {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF"))
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, err
	}
	if v < 100_000_000_000 {
		return 0, fmt.Errorf("%w: timestamp %q must be 13-digit ms or 16-digit us", timeline.ErrInvalidTimestamp, raw)
	}
	return ingestcsv.NormalizeEpochMicros(v)
}

func parseDecimalCell(raw string, allowNeg bool) (fixed.Int128, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, ", \t\r\n") {
		return fixed.Int128{}, fmt.Errorf("%w: invalid decimal %q", ErrInvalidBinanceCSV, raw)
	}
	v, err := fixed.ParseQuantize(s, fixed.Int128{}, fixed.RoundTrunc)
	if err != nil {
		return fixed.Int128{}, fmt.Errorf("%w: %w", ErrInvalidBinanceCSV, err)
	}
	if !allowNeg && v.Sign() < 0 {
		return fixed.Int128{}, fmt.Errorf("%w: %w", ErrInvalidBinanceCSV, fixed.ErrNegative)
	}
	return v, nil
}

func isBlankRecord(rec []string) bool {
	for _, c := range rec {
		if strings.TrimSpace(c) != "" {
			return false
		}
	}
	return true
}

type FundingRequest struct {
	Board    spec.Board
	Symbol   string
	Interner spec.MutableInterner
}

type fundingRow struct {
	tsUs int64
	rate fixed.Int128
}

func parseFundingHeader(rec []string) (int, int, bool) {
	timeCol, rateCol := -1, -1
	for idx, raw := range rec {
		col := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF")))
		switch col {
		case "calc_time", "funding_time", "timestamp":
			timeCol = idx
		case "last_funding_rate", "funding_rate":
			rateCol = idx
		}
	}
	if timeCol >= 0 && rateCol >= 0 {
		return timeCol, rateCol, true
	}
	return 0, 2, false
}

func detectFundingColumns(rec []string) (int, int, bool) {
	if tc, rc, isHdr := parseFundingHeader(rec); isHdr {
		return tc, rc, true
	}
	if len(rec) == 2 {
		return 0, 1, false
	}
	return 0, 2, false
}

func parseFundingRow(rec []string, timeCol, rateCol int) (fundingRow, error) {
	if len(rec) <= max(timeCol, rateCol) {
		return fundingRow{}, fmt.Errorf("expected at least %d columns, got %d", max(timeCol, rateCol)+1, len(rec))
	}
	tsUs, err := parseEpochCell(rec[timeCol])
	if err != nil {
		return fundingRow{}, fmt.Errorf("calc_time: %w", err)
	}
	rate, err := parseDecimalCell(rec[rateCol], true)
	if err != nil {
		return fundingRow{}, fmt.Errorf("funding_rate: %w", err)
	}
	return fundingRow{tsUs: tsUs, rate: rate}, nil
}

type fundingParser struct {
	timeCol, rateCol int
	seenHeaderCheck  bool
}

func (p *fundingParser) parseNext(rec []string, lineNo int) (fundingRow, bool, error) {
	if isBlankRecord(rec) {
		return fundingRow{}, false, nil
	}
	if !p.seenHeaderCheck {
		p.seenHeaderCheck = true
		var isHdr bool
		p.timeCol, p.rateCol, isHdr = detectFundingColumns(rec)
		if isHdr {
			return fundingRow{}, false, nil
		}
	}
	row, err := parseFundingRow(rec, p.timeCol, p.rateCol)
	if err != nil {
		return fundingRow{}, false, fmt.Errorf("%w: line %d: %w", ErrInvalidBinanceCSV, lineNo, err)
	}
	return row, true, nil
}

func readFundingRows(r io.Reader) ([]fundingRow, error) {
	text, err := readBinanceCSVText(r)
	if err != nil {
		return nil, err
	}
	cr := csv.NewReader(strings.NewReader(text))
	cr.FieldsPerRecord = -1
	var rows []fundingRow
	p := fundingParser{timeCol: 0, rateCol: 2}
	for lineNo := 1; ; lineNo++ {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidBinanceCSV, lineNo, err)
		}
		row, keep, err := p.parseNext(rec, lineNo)
		if err != nil {
			return nil, err
		}
		if keep {
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no funding rate rows found", ErrInvalidBinanceCSV)
	}
	return rows, nil
}

func LoadFunding(r io.Reader, req FundingRequest) ([]timeline.Fact, error) {
	if req.Interner == nil {
		return nil, fmt.Errorf("%w: nil interner", ErrInvalidBinanceCSV)
	}
	sym, err := ingestcsv.ValidateSymbol(req.Symbol)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidBinanceCSV, err)
	}
	board := req.Board
	if board == "" {
		board = spec.BoardPERP
	}
	if !board.Valid() {
		return nil, fmt.Errorf("%w: invalid board %q", ErrInvalidBinanceCSV, board)
	}
	rows, err := readFundingRows(r)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].tsUs < rows[j].tsUs
	})
	id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: sym}
	key := req.Interner.Intern(id, board)
	out := make([]timeline.Fact, 0, len(rows))
	for i, row := range rows {
		if i > 0 && rows[i-1].tsUs == row.tsUs {
			if rows[i-1].rate != row.rate {
				return nil, fmt.Errorf("%w: conflicting duplicate funding rate at %d", ErrInvalidBinanceCSV, row.tsUs)
			}
			continue
		}
		ts := timeline.Timestamps{SourceEvent: row.tsUs, SourceAvailable: row.tsUs, LocalReceived: row.tsUs, IngestSeq: uint64(len(out) + 1)}
		out = append(out, timeline.NewFundingRateFact(ts, key, row.rate, fixed.Int128{}))
	}
	return out, nil
}
