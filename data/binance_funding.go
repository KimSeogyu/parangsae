package data

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/timeline"
)

type parsedSeriesRow struct {
	ts  timeline.UtcMicros
	rec intpit.SeriesRecord
}

// LoadBinanceVisionFunding parses a Binance Vision funding-rate CSV into FactSeries observations.
func LoadBinanceVisionFunding(r io.Reader, symbol string) (*timeline.Stream, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil reader", ErrInvalidCSV)
	}
	sym, err := validateSymbol(symbol)
	if err != nil {
		return nil, err
	}
	text, err := readBoundedText(r)
	if err != nil {
		return nil, err
	}
	cr := csv.NewReader(strings.NewReader(text))
	cr.FieldsPerRecord = -1
	rows, err := readBinanceFundingRows(cr, sym)
	if err != nil {
		return nil, err
	}
	return rowsToSeriesStream(rows)
}

func parseEpochCell(raw string) (timeline.UtcMicros, error) {
	s := strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF"))
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, err
	}
	return normalizeEpochMicros(v)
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

func readBinanceFundingRows(cr *csv.Reader, sym string) ([]parsedSeriesRow, error) {
	var rows []parsedSeriesRow
	timeCol, rateCol := 0, 2
	firstNonBlank := true
	for lineNo := 1; ; lineNo++ {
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
		if firstNonBlank {
			firstNonBlank = false
			var isHdr bool
			timeCol, rateCol, isHdr = detectFundingColumns(rec)
			if isHdr {
				continue
			}
		}
		row, err := parseBinanceFundingRow(rec, sym, timeCol, rateCol)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, lineNo, err)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no funding rate rows found", ErrInvalidCSV)
	}
	return rows, nil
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

func parseBinanceFundingRow(rec []string, sym string, timeCol, rateCol int) (parsedSeriesRow, error) {
	if len(rec) <= max(timeCol, rateCol) {
		return parsedSeriesRow{}, fmt.Errorf("expected at least %d columns, got %d", max(timeCol, rateCol)+1, len(rec))
	}
	tsUs, err := parseEpochCell(rec[timeCol])
	if err != nil {
		return parsedSeriesRow{}, fmt.Errorf("calc_time: %w", err)
	}
	ticks, err := parseDecimalString(rec[rateCol])
	if err != nil {
		return parsedSeriesRow{}, fmt.Errorf("funding_rate: %w", err)
	}
	val, exp, err := intpit.CanonicalMetricValue(ticks, intpit.MinMetricScaleExp)
	if err != nil {
		return parsedSeriesRow{}, err
	}
	dt := timeline.DateFromKSTMicros(tsUs)
	sr, err := intpit.ValidateSeriesRecord(intpit.SeriesRecord{
		Date:        dt,
		Series:      "funding_rate",
		Symbol:      sym,
		Unit:        intpit.UnitRatio,
		Value:       val,
		ScaleExp:    exp,
		AvailableTs: timeline.NewAvailableTs(tsUs),
	})
	if err != nil {
		return parsedSeriesRow{}, err
	}
	return parsedSeriesRow{ts: tsUs, rec: sr}, nil
}

func rowsToSeriesStream(rows []parsedSeriesRow) (*timeline.Stream, error) {
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i].ts < rows[j].ts
	})
	facts := make([]timeline.Fact, 0, len(rows))
	for i, r := range rows {
		if i > 0 && rows[i-1].ts == r.ts {
			if rows[i-1].rec != r.rec {
				return nil, fmt.Errorf("%w: conflicting duplicate funding rate at %d", ErrInvalidCSV, r.ts)
			}
			continue
		}
		facts = append(facts, timeline.Fact{
			TS: timeline.Timestamps{
				Event:     timeline.NewEventTs(r.ts),
				Available: timeline.NewAvailableTs(r.ts),
				Received:  timeline.NewReceivedTs(r.ts),
			},
			Seq:     uint64(len(facts) + 1),
			Symbol:  r.rec.Symbol,
			Kind:    timeline.FactSeries,
			Payload: r.rec,
		})
	}
	return timeline.NewStream(facts)
}
