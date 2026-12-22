package instrpcta

import (
	"encoding/csv"
	"errors"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	regimedetector "parangsae/internal/sleeves/regimedetector"
)

func indexCSVHeader(header []string) map[string]int {
	colIdx := make(map[string]int, len(header))
	for i, h := range header {
		colIdx[strings.ToLower(strings.TrimSpace(h))] = i
	}
	return colIdx
}

func readBarsCSV(path string, devFence bool) ([]Bar, error) {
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
	colIdx := indexCSVHeader(header)

	var bars []Bar
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		bar, keep, err := parseBarCSVRecord(rec, colIdx, devFence)
		if err != nil {
			return nil, err
		}
		if keep {
			bars = append(bars, bar)
		}
	}
	return sortBarsCopy(bars), nil
}

func parseBarCSVRecord(rec []string, colIdx map[string]int, devFence bool) (Bar, bool, error) {
	idx, ok := colIdx["date"]
	if !ok || idx >= len(rec) {
		return Bar{}, false, nil
	}
	d := strings.TrimSpace(rec[idx])
	if d == "" {
		return Bar{}, false, nil
	}
	if devFence {
		if err := regimedetector.ValidateDevDate(d); err != nil {
			return Bar{}, false, err
		}
	}
	closeVal := parseFloatOr(rec, colIdx, "close", 0)
	if closeVal <= 0 {
		return Bar{}, false, nil
	}
	return normalizeBar(Bar{
		Date:     d,
		Open:     parseFloatOr(rec, colIdx, "open", 0),
		High:     parseFloatOr(rec, colIdx, "high", 0),
		Low:      parseFloatOr(rec, colIdx, "low", 0),
		Close:    closeVal,
		AdjClose: parseFloatOr(rec, colIdx, "adj_close", closeVal),
		AdjOpen:  parseFloatOr(rec, colIdx, "adj_open", 0),
		Volume:   parseFloatOr(rec, colIdx, "volume", 0),
	}), true, nil
}

func parseFloatOr(rec []string, colIdx map[string]int, name string, fallback float64) float64 {
	idx, ok := colIdx[name]
	if !ok || idx >= len(rec) {
		return fallback
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(rec[idx]), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return fallback
	}
	return v
}

func readRateCSV(path string, devFence bool) ([]RatePoint, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	r := csv.NewReader(f)
	if _, err := r.Read(); err != nil {
		return nil, err
	}
	var pts []RatePoint
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		pt, keep, err := parseRateRecord(rec, devFence)
		if err != nil {
			return nil, err
		}
		if keep {
			pts = append(pts, pt)
		}
	}
	return sortRatesCopy(pts), nil
}

func parseRateRecord(rec []string, devFence bool) (RatePoint, bool, error) {
	if len(rec) < 2 {
		return RatePoint{}, false, nil
	}
	d := strings.TrimSpace(rec[0])
	if devFence {
		if err := regimedetector.ValidateDevDate(d); err != nil {
			return RatePoint{}, false, err
		}
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(rec[1]), 64)
	if err != nil {
		return RatePoint{}, false, nil
	}
	return RatePoint{Date: d, RateAnnual: v}, true, nil
}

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
		return regimedetector.FundingPoint{}, false, nil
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
		return regimedetector.FundingPoint{}, false, nil
	}
	mark := 0.0
	if cols.hasMark && cols.markIdx < len(rec) {
		mark, _ = strconv.ParseFloat(strings.TrimSpace(rec[cols.markIdx]), 64)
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
			return nil, err
		}
		if keep {
			pts = append(pts, pt)
		}
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].TimeMS < pts[j].TimeMS })
	return pts, nil
}

func writeBarsCSV(path string, bars []Bar) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	w := csv.NewWriter(f)
	if err := w.Write([]string{"date", "open", "high", "low", "close", "adj_close", "adj_open", "volume"}); err != nil {
		return err
	}
	for _, b := range bars {
		rec := []string{
			b.Date,
			strconv.FormatFloat(b.Open, 'f', 8, 64),
			strconv.FormatFloat(b.High, 'f', 8, 64),
			strconv.FormatFloat(b.Low, 'f', 8, 64),
			strconv.FormatFloat(b.Close, 'f', 8, 64),
			strconv.FormatFloat(b.AdjClose, 'f', 8, 64),
			strconv.FormatFloat(b.AdjOpen, 'f', 8, 64),
			strconv.FormatFloat(b.Volume, 'f', 2, 64),
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

func writeRateCSV(path string, pts []RatePoint) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	w := csv.NewWriter(f)
	if err := w.Write([]string{"date", "rate_annual"}); err != nil {
		return err
	}
	for _, p := range pts {
		if err := w.Write([]string{p.Date, strconv.FormatFloat(p.RateAnnual, 'f', 8, 64)}); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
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
