package binancevision

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	ingestcsv "github.com/KimSeogyu/parangsae/internal/ingest/csv"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrTimestampMismatch = errors.New("binancevision: mark and index timestamps mismatch")

type MarkIndexRequest struct {
	Board            spec.Board
	Symbol           string
	ExpectedInterval string
	Interner         spec.MutableInterner
}

type closeKlineRow struct {
	openUs   int64
	closeUs  int64
	interval string
	closePx  fixed.Int128
}

func parseCloseKlineRow(rec []string) (closeKlineRow, error) {
	if len(rec) < 7 {
		return closeKlineRow{}, fmt.Errorf("expected at least 7 kline columns, got %d", len(rec))
	}
	openUs, err := parseEpochCell(rec[0])
	if err != nil {
		return closeKlineRow{}, fmt.Errorf("open_time: %w", err)
	}
	closeUs, err := parseEpochCell(rec[6])
	if err != nil {
		return closeKlineRow{}, fmt.Errorf("close_time: %w", err)
	}
	iv, err := klineInterval(openUs, closeUs)
	if err != nil {
		return closeKlineRow{}, err
	}
	px, err := parseDecimalCell(rec[4], false)
	if err != nil || px.Sign() <= 0 {
		return closeKlineRow{}, fmt.Errorf("positive close price required")
	}
	return closeKlineRow{openUs: openUs, closeUs: closeUs, interval: iv, closePx: px}, nil
}

func parseCloseKlineLine(rec []string, lineNo int, label string) (closeKlineRow, bool, error) {
	if isBlankRecord(rec) || isKlineHeaderLine(lineNo, rec) {
		return closeKlineRow{}, false, nil
	}
	row, err := parseCloseKlineRow(rec)
	if err != nil {
		return closeKlineRow{}, false, fmt.Errorf("%w: %s line %d: %w", ErrInvalidBinanceCSV, label, lineNo, err)
	}
	return row, true, nil
}

func readCloseKlineSeries(r io.Reader, label, expectedInterval string) ([]closeKlineRow, string, error) {
	text, err := readBinanceCSVText(r)
	if err != nil {
		return nil, "", err
	}
	cr := csv.NewReader(strings.NewReader(text))
	cr.FieldsPerRecord = -1
	var rows []closeKlineRow
	var detected string
	for lineNo := 1; ; lineNo++ {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", fmt.Errorf("%w: %s line %d: %w", ErrInvalidBinanceCSV, label, lineNo, err)
		}
		row, keep, err := parseCloseKlineLine(rec, lineNo, label)
		if err != nil {
			return nil, "", err
		}
		if !keep {
			continue
		}
		if detected, err = trackDetectedInterval(detected, row.interval); err != nil {
			return nil, "", err
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, "", fmt.Errorf("%w: %s has no rows", ErrInvalidBinanceCSV, label)
	}
	if expectedInterval != "" && detected != expectedInterval {
		return nil, "", fmt.Errorf("%w: %s interval mismatch want %q got %q", ErrInvalidBinanceCSV, label, expectedInterval, detected)
	}
	deduped, err := sortAndDedupCloseRows(rows, label)
	return deduped, detected, err
}

func sortAndDedupCloseRows(rows []closeKlineRow, label string) ([]closeKlineRow, error) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].closeUs != rows[j].closeUs {
			return rows[i].closeUs < rows[j].closeUs
		}
		return rows[i].openUs < rows[j].openUs
	})
	type tsKey struct {
		openUs, closeUs int64
	}
	seen := make(map[tsKey]fixed.Int128, len(rows))
	out := make([]closeKlineRow, 0, len(rows))
	for _, r := range rows {
		tk := tsKey{openUs: r.openUs, closeUs: r.closeUs}
		if prev, ok := seen[tk]; ok {
			if prev != r.closePx {
				return nil, fmt.Errorf("%w: %s conflicting duplicate at %d", ErrInvalidBinanceCSV, label, r.closeUs)
			}
			continue
		}
		seen[tk] = r.closePx
		out = append(out, r)
	}
	return out, nil
}

func LoadMarkIndex(markReader, indexReader io.Reader, req MarkIndexRequest) ([]timeline.Fact, string, error) {
	if req.Interner == nil {
		return nil, "", fmt.Errorf("%w: nil interner", ErrInvalidBinanceCSV)
	}
	sym, err := ingestcsv.ValidateSymbol(req.Symbol)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrInvalidBinanceCSV, err)
	}
	board := req.Board
	if board == "" {
		board = spec.BoardPERP
	}
	if !board.Valid() {
		return nil, "", fmt.Errorf("%w: invalid board %q", ErrInvalidBinanceCSV, board)
	}
	expected := strings.TrimSpace(req.ExpectedInterval)
	markRows, markIV, err := readCloseKlineSeries(markReader, "mark", expected)
	if err != nil {
		return nil, "", err
	}
	indexRows, indexIV, err := readCloseKlineSeries(indexReader, "index", expected)
	if err != nil {
		return nil, "", err
	}
	if markIV != indexIV || len(markRows) != len(indexRows) {
		return nil, "", fmt.Errorf("%w: mark(%s,%d) vs index(%s,%d)", ErrTimestampMismatch, markIV, len(markRows), indexIV, len(indexRows))
	}
	id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: sym}
	key := req.Interner.Intern(id, board)
	out := make([]timeline.Fact, len(markRows))
	for i := range markRows {
		m, idx := markRows[i], indexRows[i]
		if m.openUs != idx.openUs || m.closeUs != idx.closeUs {
			return nil, "", fmt.Errorf("%w: row %d mark(%d..%d) != index(%d..%d)", ErrTimestampMismatch, i, m.openUs, m.closeUs, idx.openUs, idx.closeUs)
		}
		ts := timeline.Timestamps{SourceEvent: m.openUs, SourceAvailable: m.closeUs, LocalReceived: m.closeUs, IngestSeq: uint64(i + 1)}
		out[i] = timeline.NewMarkIndexFact(ts, key, timeline.MarkIndexPayload{Mark: m.closePx, Index: idx.closePx})
	}
	return out, markIV, nil
}
