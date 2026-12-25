package binancevision

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	ingestcsv "github.com/KimSeogyu/parangsae/internal/ingest/csv"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	microsPerSec       int64 = 1_000_000
	microsPerMilli     int64 = 1_000
	microsPerMinute    int64 = 60 * microsPerSec
	microsPerDay       int64 = 24 * 60 * microsPerMinute
	supportedIntervals       = "1m, 5m, 15m, 1h or 1d"
)

var ErrInvalidBinanceCSV = errors.New("binancevision: invalid csv")

type KlineRequest struct {
	Market           spec.MarketType
	Board            spec.Board
	Symbol           string
	ExpectedInterval string
	Interner         spec.MutableInterner
}

type klineRow struct {
	openUs   int64
	closeUs  int64
	interval string
	bar      timeline.BarPayload
}

func intervalSpan(iv string) (int64, bool) {
	switch iv {
	case "1m":
		return microsPerMinute, true
	case "5m":
		return 5 * microsPerMinute, true
	case "15m":
		return 15 * microsPerMinute, true
	case "1h":
		return 60 * microsPerMinute, true
	case "1d":
		return microsPerDay, true
	default:
		return 0, false
	}
}

func klineInterval(openUs, closeUs int64) (string, error) {
	for _, lastUnit := range [2]int64{1, microsPerMilli} {
		span := closeUs - openUs + lastUnit
		for _, iv := range []string{"1m", "5m", "15m", "1h", "1d"} {
			wantSpan, _ := intervalSpan(iv)
			if span != wantSpan {
				continue
			}
			if iv == "1d" {
				t := time.UnixMicro(openUs).UTC()
				if t.Hour() != 0 || t.Minute() != 0 || t.Second() != 0 || t.Nanosecond() != 0 {
					return "", fmt.Errorf("daily kline with open_time %d does not start at 00:00 UTC", openUs)
				}
			}
			return iv, nil
		}
	}
	return "", fmt.Errorf("open_time (%d) to close_time (%d) is no supported interval: %s", openUs, closeUs, supportedIntervals)
}

func isValidBarOHLC(b timeline.BarPayload) bool {
	if b.Open.IsZero() && b.High.IsZero() && b.Low.IsZero() && b.Volume.IsZero() {
		return true
	}
	if b.Open.IsZero() || b.High.IsZero() || b.Low.IsZero() || b.Close.IsZero() {
		return false
	}
	return b.Low.Cmp(b.Open) <= 0 && b.Low.Cmp(b.Close) <= 0 && b.Open.Cmp(b.High) <= 0 && b.Close.Cmp(b.High) <= 0
}

func parseKlineRow(rec []string, sym string, cal spec.Calendar) (klineRow, error) {
	if len(rec) < 7 {
		return klineRow{}, fmt.Errorf("expected at least 7 kline columns, got %d", len(rec))
	}
	openUs, err := parseEpochCell(rec[0])
	if err != nil {
		return klineRow{}, fmt.Errorf("open_time: %w", err)
	}
	closeUs, err := parseEpochCell(rec[6])
	if err != nil {
		return klineRow{}, fmt.Errorf("close_time: %w", err)
	}
	iv, err := klineInterval(openUs, closeUs)
	if err != nil {
		return klineRow{}, err
	}
	var prices [4]fixed.Int128
	for i := range 4 {
		if prices[i], err = parseDecimalCell(rec[i+1], false); err != nil {
			return klineRow{}, err
		}
	}
	vol, err := parseDecimalCell(rec[5], false)
	if err != nil {
		return klineRow{}, err
	}
	dt := cal.TradingDateAt(closeUs)
	var flags uint16
	if prices[0].IsZero() || vol.IsZero() {
		flags |= timeline.FactFlagBarHalted
	} else {
		flags |= timeline.FactFlagBarVerifiedRaw
	}
	bar := timeline.BarPayload{
		Symbol: sym, Date: dt, Open: prices[0], High: prices[1], Low: prices[2], Close: prices[3],
		Volume: vol, Flags: flags,
	}
	if !isValidBarOHLC(bar) {
		return klineRow{}, fmt.Errorf("invalid OHLC bounds on %s", dt.ISO())
	}
	return klineRow{openUs: openUs, closeUs: closeUs, interval: iv, bar: bar}, nil
}

func isKlineHeaderLine(lineNo int, rec []string) bool {
	return lineNo == 1 && strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(rec[0], "\uFEFF")), "open_time")
}

func trackDetectedInterval(detected, cur string) (string, error) {
	if detected == "" {
		return cur, nil
	}
	if cur != detected {
		return "", fmt.Errorf("%w: mixed kline intervals %q and %q", ErrInvalidBinanceCSV, detected, cur)
	}
	return detected, nil
}

func parseKlineLine(rec []string, lineNo int, sym string, cal spec.Calendar) (klineRow, bool, error) {
	if isBlankRecord(rec) || isKlineHeaderLine(lineNo, rec) {
		return klineRow{}, false, nil
	}
	row, err := parseKlineRow(rec, sym, cal)
	if err != nil {
		return klineRow{}, false, fmt.Errorf("%w: line %d: %w", ErrInvalidBinanceCSV, lineNo, err)
	}
	return row, true, nil
}

func readKlineRows(r io.Reader, sym string, expectedInterval string) ([]klineRow, string, error) {
	text, err := readBinanceCSVText(r)
	if err != nil {
		return nil, "", err
	}
	cal, err := spec.CalendarByName("24x7")
	if err != nil {
		return nil, "", err
	}
	cr := csv.NewReader(strings.NewReader(text))
	cr.FieldsPerRecord = -1
	rows, detected, err := scanKlineCSV(cr, sym, cal)
	if err != nil {
		return nil, "", err
	}
	if len(rows) == 0 {
		return nil, "", fmt.Errorf("%w: no kline rows found", ErrInvalidBinanceCSV)
	}
	if expectedInterval != "" && detected != expectedInterval {
		return nil, "", fmt.Errorf("%w: interval mismatch want %q got %q", ErrInvalidBinanceCSV, expectedInterval, detected)
	}
	return rows, detected, nil
}

func scanKlineCSV(cr *csv.Reader, sym string, cal spec.Calendar) ([]klineRow, string, error) {
	var rows []klineRow
	var detected string
	for lineNo := 1; ; lineNo++ {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return rows, detected, nil
		}
		if err != nil {
			return nil, "", fmt.Errorf("%w: line %d: %w", ErrInvalidBinanceCSV, lineNo, err)
		}
		row, keep, err := parseKlineLine(rec, lineNo, sym, cal)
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
}

func LoadKlines(r io.Reader, req KlineRequest) ([]timeline.Fact, string, error) {
	if req.Interner == nil {
		return nil, "", fmt.Errorf("%w: nil interner", ErrInvalidBinanceCSV)
	}
	if req.Market != spec.MarketSpot && req.Market != spec.MarketPerp {
		return nil, "", fmt.Errorf("%w: invalid binance market %q", ErrInvalidBinanceCSV, req.Market)
	}
	sym, err := ingestcsv.ValidateSymbol(req.Symbol)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrInvalidBinanceCSV, err)
	}
	board := req.Board
	if board == "" {
		board = spec.BoardSPOT
		if req.Market == spec.MarketPerp {
			board = spec.BoardPERP
		}
	}
	if !board.Valid() {
		return nil, "", fmt.Errorf("%w: invalid board %q", ErrInvalidBinanceCSV, board)
	}
	rows, iv, err := readKlineRows(r, sym, strings.TrimSpace(req.ExpectedInterval))
	if err != nil {
		return nil, "", err
	}
	facts, err := buildKlineFacts(rows, spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: req.Market, NativeSymbol: sym}, board, req.Interner)
	return facts, iv, err
}

func buildKlineFacts(rows []klineRow, id spec.InstrumentID, board spec.Board, interner spec.MutableInterner) ([]timeline.Fact, error) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].closeUs != rows[j].closeUs {
			return rows[i].closeUs < rows[j].closeUs
		}
		return rows[i].openUs < rows[j].openUs
	})
	type dupKey struct {
		openUs, closeUs int64
	}
	seen := make(map[dupKey]timeline.BarPayload, len(rows))
	out := make([]timeline.Fact, 0, len(rows))
	key := interner.Intern(id, board)
	var curDay timeline.Date
	var priorClose, latestClose fixed.Int128
	for _, r := range rows {
		dk := dupKey{openUs: r.openUs, closeUs: r.closeUs}
		if prev, ok := seen[dk]; ok {
			if prev != r.bar {
				return nil, fmt.Errorf("%w: conflicting duplicate kline at %d", ErrInvalidBinanceCSV, r.closeUs)
			}
			continue
		}
		seen[dk] = r.bar
		bar := r.bar
		if bar.Date != curDay {
			curDay, priorClose = bar.Date, latestClose
		}
		if !bar.Close.IsZero() {
			latestClose = bar.Close
		}
		bar.PrevClose = priorClose
		ts := timeline.Timestamps{SourceEvent: r.openUs, SourceAvailable: r.closeUs, LocalReceived: r.closeUs, IngestSeq: uint64(len(out) + 1)}
		out = append(out, timeline.NewBarFact(ts, key, bar))
	}
	return out, nil
}
