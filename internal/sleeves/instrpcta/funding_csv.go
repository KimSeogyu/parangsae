package instrpcta

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	regimedetector "github.com/KimSeogyu/parangsae/internal/sleeves/regimedetector"
)

type fundingCols struct {
	msIdx   int
	dateIdx int
	rateIdx int
	markIdx int
	hasMark bool
}

func parseFundingCols(header []string) fundingCols {
	colIdx := indexCSVHeader(header)
	msIdx, okMS := colIdx["funding_time_ms"]
	if !okMS {
		msIdx = colIdx["time_ms"]
	}
	rateIdx, okRate := colIdx["funding_rate"]
	if !okRate {
		rateIdx = colIdx["rate"]
	}
	markIdx, hasMark := colIdx["mark_price"]
	return fundingCols{
		msIdx:   msIdx,
		dateIdx: colIdx["date"],
		rateIdx: rateIdx,
		markIdx: markIdx,
		hasMark: hasMark,
	}
}

func parseFundingRecord(rec []string, cols fundingCols, symbol string, devFence bool) (regimedetector.FundingPoint, bool, error) {
	if cols.msIdx >= len(rec) || cols.dateIdx >= len(rec) || cols.rateIdx >= len(rec) {
		return regimedetector.FundingPoint{}, false, nil
	}
	ms, err := strconv.ParseInt(strings.TrimSpace(rec[cols.msIdx]), 10, 64)
	if err != nil {
		return regimedetector.FundingPoint{}, false, fmt.Errorf("funding time: %w", err)
	}
	d := strings.TrimSpace(rec[cols.dateIdx])
	if devFence {
		if err := regimedetector.ValidateDevUnixMS(ms); err != nil {
			return regimedetector.FundingPoint{}, false, err
		}
		if err := regimedetector.ValidateDevDate(d); err != nil {
			return regimedetector.FundingPoint{}, false, err
		}
	}
	rate, err := strconv.ParseFloat(strings.TrimSpace(rec[cols.rateIdx]), 64)
	if err != nil {
		return regimedetector.FundingPoint{}, false, fmt.Errorf("funding rate on %s: %w", d, err)
	}
	mark := 0.0
	if cols.hasMark && cols.markIdx < len(rec) {
		mark, err = strconv.ParseFloat(strings.TrimSpace(rec[cols.markIdx]), 64)
		if err != nil {
			return regimedetector.FundingPoint{}, false, fmt.Errorf("mark price on %s: %w", d, err)
		}
	}
	return regimedetector.FundingPoint{
		Symbol:    symbol,
		TimeMS:    ms,
		Date:      d,
		Rate:      rate,
		MarkPrice: mark,
	}, true, nil
}

func readFundingCSV(path, symbol string, devFence bool) ([]regimedetector.FundingPoint, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	r := csv.NewReader(f)
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	cols := parseFundingCols(header)

	var pts []regimedetector.FundingPoint
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		pt, keep, err := parseFundingRecord(rec, cols, symbol, devFence)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if keep {
			pts = append(pts, pt)
		}
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].TimeMS < pts[j].TimeMS })
	return pts, nil
}

func writeFundingCSV(path string, pts []regimedetector.FundingPoint) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	w := csv.NewWriter(f)
	if err := w.Write([]string{"symbol", "funding_time_ms", "date", "funding_rate", "mark_price"}); err != nil {
		return err
	}
	for _, p := range pts {
		rec := []string{
			p.Symbol,
			strconv.FormatInt(p.TimeMS, 10),
			p.Date,
			strconv.FormatFloat(p.Rate, 'f', 10, 64),
			strconv.FormatFloat(p.MarkPrice, 'f', 4, 64),
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}
