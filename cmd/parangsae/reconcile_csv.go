package main

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const maxKRXRawCSVBytes int64 = 64 << 20

type rawCSVRow struct {
	date                   timeline.Date
	open, high, low, close fixed.Int128
	volume                 fixed.Int128
}

type krxCSVRequest struct {
	path     string
	symbol   string
	board    spec.Board
	fromDate timeline.Date
	toDate   timeline.Date
}

type parsedYMD struct {
	y int
	m int
	d int
}

func parseDateTriplet(parts []string) (parsedYMD, bool) {
	y, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	d, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || y < 1990 || y > 2100 {
		return parsedYMD{}, false
	}
	if m < 1 || m > 12 || d < 1 || d > 31 {
		return parsedYMD{}, false
	}
	return parsedYMD{y: y, m: m, d: d}, true
}

func parseCSVDate(raw string) (timeline.Date, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return timeline.Date{}, timeline.ErrInvalidDate
	}
	if dt, err := timeline.ParseDate(s); err == nil {
		return dt, nil
	}
	parts := strings.Split(strings.NewReplacer("/", "-", ".", "-").Replace(s), "-")
	if len(parts) != 3 {
		return timeline.Date{}, fmt.Errorf("%w: %q", timeline.ErrInvalidDate, raw)
	}
	ymd, ok := parseDateTriplet(parts)
	if !ok {
		return timeline.Date{}, fmt.Errorf("%w: %q", timeline.ErrInvalidDate, raw)
	}
	dt := timeline.MakeDate(ymd.y, time.Month(ymd.m), ymd.d)
	if dt.Year() != ymd.y || int(dt.Month()) != ymd.m || dt.Day() != ymd.d {
		return timeline.Date{}, fmt.Errorf("%w: %q", timeline.ErrInvalidDate, raw)
	}
	return dt, nil
}

func parseCSVUnsignedInt(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, fmt.Errorf("empty numeric field")
	}
	cleaned := strings.ReplaceAll(s, ",", "")
	if cleaned == "" {
		return 0, fmt.Errorf("invalid numeric field %q", raw)
	}
	for i := 0; i < len(cleaned); i++ {
		if cleaned[i] < '0' || cleaned[i] > '9' {
			return 0, fmt.Errorf("invalid numeric field %q", raw)
		}
	}
	return strconv.ParseInt(cleaned, 10, 64)
}

func readKRXCSVText(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	rawBytes, err := io.ReadAll(io.LimitReader(f, maxKRXRawCSVBytes+1))
	if err != nil {
		return "", err
	}
	if int64(len(rawBytes)) > maxKRXRawCSVBytes {
		return "", fmt.Errorf("krx csv %s: exceeds size limit", path)
	}
	rawBytes = bytes.TrimPrefix(rawBytes, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(rawBytes) {
		return string(rawBytes), nil
	}
	return opendart.DecodeCP949(rawBytes), nil
}

func parseKRXCSVHeader(path string, header []string) (map[string]int, int, error) {
	colIdx := map[string]int{
		"date": -1, "open": -1, "high": -1, "low": -1, "close": -1, "volume": -1,
	}
	for idx, col := range header {
		clean := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(col, "\uFEFF")))
		switch clean {
		case "일자", "date":
			colIdx["date"] = idx
		case "시가", "open":
			colIdx["open"] = idx
		case "고가", "high":
			colIdx["high"] = idx
		case "저가", "low":
			colIdx["low"] = idx
		case "종가", "close":
			colIdx["close"] = idx
		case "거래량", "volume":
			colIdx["volume"] = idx
		}
	}
	maxCol := 0
	for name, idx := range colIdx {
		if idx < 0 {
			return nil, 0, fmt.Errorf("krx csv %s: missing required column %q", path, name)
		}
		if idx > maxCol {
			maxCol = idx
		}
	}
	return colIdx, maxCol, nil
}

func isBlankCSVRecord(rec []string) bool {
	for _, cell := range rec {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}

func parseCSVNonNegInt128(raw string) (fixed.Int128, error) {
	v, err := parseCSVUnsignedInt(raw)
	if err != nil {
		return fixed.Int128{}, err
	}
	return fixed.Int128FromInt(v)
}

func parseKRXCSVRow(path string, lineNo int, rec []string, colIdx map[string]int) (rawCSVRow, error) {
	dt, err := parseCSVDate(rec[colIdx["date"]])
	if err != nil {
		return rawCSVRow{}, fmt.Errorf("krx csv %s line %d date: %w", path, lineNo, err)
	}
	fields := [5]string{"open", "high", "low", "close", "volume"}
	var vals [5]fixed.Int128
	for i, name := range fields {
		v, pErr := parseCSVNonNegInt128(rec[colIdx[name]])
		if pErr != nil {
			return rawCSVRow{}, fmt.Errorf("krx csv %s line %d %s: %w", path, lineNo, name, pErr)
		}
		vals[i] = v
	}
	row := rawCSVRow{date: dt, open: vals[0], high: vals[1], low: vals[2], close: vals[3], volume: vals[4]}
	probe := timeline.BarPayload{Open: row.open, High: row.high, Low: row.low, Close: row.close, Volume: row.volume}
	if !isBarHalted(probe) && !isBarOHLCValid(probe) {
		return rawCSVRow{}, fmt.Errorf("krx csv %s line %d (%s): invalid OHLC bounds", path, lineNo, dt.ISO())
	}
	return row, nil
}

func readKRXCSVRows(path string, cr *csv.Reader, colIdx map[string]int, maxCol int) (map[int]rawCSVRow, error) {
	byDate := make(map[int]rawCSVRow)
	lineNo := 1
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		lineNo++
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d: %w", path, lineNo, err)
		}
		if isBlankCSVRecord(rec) {
			continue
		}
		if len(rec) <= maxCol {
			return nil, fmt.Errorf("krx csv %s line %d: expected at least %d columns, got %d", path, lineNo, maxCol+1, len(rec))
		}
		parsed, err := parseKRXCSVRow(path, lineNo, rec, colIdx)
		if err != nil {
			return nil, err
		}
		k := parsed.date.Int()
		if prev, exists := byDate[k]; exists && prev != parsed {
			return nil, fmt.Errorf("krx csv %s line %d (%s): conflicting duplicate date", path, lineNo, parsed.date.ISO())
		}
		byDate[k] = parsed
	}
	return byDate, nil
}

func buildKRXMarketBars(req krxCSVRequest, byDate map[int]rawCSVRow) []timeline.BarPayload {
	keys := make([]int, 0, len(byDate))
	for k := range byDate {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	var prevClose fixed.Int128
	out := make([]timeline.BarPayload, 0, len(keys))
	for _, k := range keys {
		row := byDate[k]
		if row.date.After(req.toDate) {
			continue
		}
		if row.date.Before(req.fromDate) {
			if !row.close.IsZero() {
				prevClose = row.close
			}
			continue
		}
		halted := row.open.IsZero() || row.volume.IsZero()
		b := timeline.BarPayload{
			Date: row.date, Symbol: req.symbol, Open: row.open, High: row.high, Low: row.low, Close: row.close, PrevClose: prevClose, Volume: row.volume,
		}
		b.Flags = setBarFlag(0, timeline.FactFlagBarHalted, halted)
		b.Flags = setBarFlag(b.Flags, timeline.FactFlagBarVerifiedRaw, !halted && isBarOnKRXTickGrid(b, req.board, row.date))
		out = append(out, b)
		if !row.close.IsZero() {
			prevClose = row.close
		}
	}
	return out
}

func LoadKRXRawCSV(req krxCSVRequest) ([]timeline.BarPayload, error) {
	if err := opendart.ValidateKRXSymbol(req.symbol); err != nil {
		return nil, err
	}
	if !isKRXBoard(req.board) {
		return nil, fmt.Errorf("%w: %q", spec.ErrInvalidID, req.board)
	}
	if req.fromDate.IsZero() || req.toDate.IsZero() || req.fromDate.After(req.toDate) {
		return nil, fmt.Errorf("krx csv %s: invalid date range %s..%s", req.symbol, req.fromDate.ISO(), req.toDate.ISO())
	}
	csvText, err := readKRXCSVText(req.path)
	if err != nil {
		return nil, err
	}
	cr := csv.NewReader(strings.NewReader(csvText))
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = false
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("krx csv %s header: %w", req.path, err)
	}
	colIdx, maxCol, err := parseKRXCSVHeader(req.path, header)
	if err != nil {
		return nil, err
	}
	byDate, err := readKRXCSVRows(req.path, cr, colIdx, maxCol)
	if err != nil {
		return nil, err
	}
	return buildKRXMarketBars(req, byDate), nil
}
