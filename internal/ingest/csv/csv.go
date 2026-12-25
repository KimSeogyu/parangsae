package csv

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type BarLoadRequest struct {
	Venue            spec.VenueID
	Market           spec.MarketType
	Board            spec.Board
	DefaultSymbol    string
	ExpectedInterval string
	Registry         *spec.Registry
	Interner         spec.MutableInterner
}

type ohlcvCols struct {
	date, open, high, low, close, volume, prevClose, symbol, maxCol int
}

type barLoadOpts struct {
	cols        ohlcvCols
	defaultSym  string
	venue       spec.VenueID
	market      spec.MarketType
	board       spec.Board
	cal         spec.Calendar
	interner    spec.MutableInterner
	skipNull    bool
	verifiedRaw bool
	interval    string
}

func LoadOHLCVCSV(r io.Reader, req BarLoadRequest) ([]timeline.Fact, string, error) {
	return loadBarCSV(r, req, false, true)
}

func LoadAdjustedOHLCVCSV(r io.Reader, req BarLoadRequest) ([]timeline.Fact, string, error) {
	return loadBarCSV(r, req, true, false)
}

func ValidateSymbol(sym string) (string, error) {
	s := strings.TrimSpace(sym)
	if len(s) == 0 || len(s) > 32 {
		return "", fmt.Errorf("%w: invalid symbol %q", ErrInvalidCSV, sym)
	}
	first := s[0]
	if (first < '0' || first > '9') && (first < 'A' || first > 'Z') {
		return "", fmt.Errorf("%w: invalid symbol %q", ErrInvalidCSV, sym)
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch < '0' || ch > '9') && (ch < 'A' || ch > 'Z') && ch != '.' && ch != '_' && ch != '-' {
			return "", fmt.Errorf("%w: invalid symbol %q", ErrInvalidCSV, sym)
		}
	}
	return s, nil
}

func loadBarCSV(r io.Reader, req BarLoadRequest, skipNull, verifiedRaw bool) ([]timeline.Fact, string, error) {
	opts, err := initBarLoadOpts(req, skipNull, verifiedRaw)
	if err != nil {
		return nil, "", err
	}
	text, err := readBoundedCSVText(r, true)
	if err != nil {
		return nil, "", err
	}
	cr := csv.NewReader(strings.NewReader(text))
	cr.FieldsPerRecord = -1
	header, err := cr.Read()
	if err != nil {
		return nil, "", fmt.Errorf("%w: header: %w", ErrInvalidCSV, err)
	}
	opts.cols, err = parseOHLCVHeader(header)
	if err != nil {
		return nil, "", err
	}
	if opts.defaultSym == "" && opts.cols.symbol < 0 {
		return nil, "", fmt.Errorf("%w: symbol required when CSV has no symbol column", ErrInvalidCSV)
	}
	stamped, err := readOHLCVRows(cr, opts)
	if err != nil {
		return nil, "", err
	}
	rows, interval, err := placeBars(stamped, opts)
	if err != nil {
		return nil, "", err
	}
	facts, err := rowsToBarFacts(rows, opts)
	return facts, interval, err
}

func initBarLoadOpts(req BarLoadRequest, skipNull, verifiedRaw bool) (barLoadOpts, error) {
	if req.Registry == nil || req.Interner == nil {
		return barLoadOpts{}, fmt.Errorf("%w: registry and interner required", ErrInvalidCSV)
	}
	if !req.Market.Valid() || (req.Board != "" && !req.Board.Valid()) {
		return barLoadOpts{}, fmt.Errorf("%w: invalid market or board", ErrInvalidCSV)
	}
	v, err := req.Registry.Venue(req.Venue)
	if err != nil {
		return barLoadOpts{}, fmt.Errorf("%w: %w", ErrInvalidCSV, err)
	}
	cal, err := spec.CalendarByName(v.ExecutionCalendar)
	if err != nil {
		return barLoadOpts{}, fmt.Errorf("%w: %w", ErrInvalidCSV, err)
	}
	var defSym string
	if strings.TrimSpace(req.DefaultSymbol) != "" {
		if defSym, err = ValidateSymbol(req.DefaultSymbol); err != nil {
			return barLoadOpts{}, err
		}
	}
	return barLoadOpts{
		defaultSym: defSym, venue: req.Venue, market: req.Market, board: req.Board,
		cal: cal, interner: req.Interner, skipNull: skipNull, verifiedRaw: verifiedRaw,
		interval: strings.TrimSpace(req.ExpectedInterval),
	}, nil
}

func parseOHLCVHeader(header []string) (ohlcvCols, error) {
	c := ohlcvCols{date: -1, open: -1, high: -1, low: -1, close: -1, volume: -1, prevClose: -1, symbol: -1}
	for idx, raw := range header {
		assignOHLCVCol(&c, strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF"))), idx)
	}
	for _, r := range []struct {
		name string
		idx  int
	}{{"date", c.date}, {"open", c.open}, {"high", c.high}, {"low", c.low}, {"close", c.close}, {"volume", c.volume}} {
		if r.idx < 0 {
			return ohlcvCols{}, fmt.Errorf("%w: missing required column %q", ErrInvalidCSV, r.name)
		}
		c.maxCol = max(c.maxCol, r.idx)
	}
	c.maxCol = max(c.maxCol, max(c.prevClose, c.symbol))
	return c, nil
}

func assignOHLCVCol(c *ohlcvCols, col string, idx int) {
	switch col {
	case "date", "timestamp", "time", "datetime", "일자":
		c.date = idx
	case "open", "시가":
		c.open = idx
	case "high", "고가":
		c.high = idx
	case "low", "저가":
		c.low = idx
	case "close", "종가":
		c.close = idx
	case "volume", "거래량":
		c.volume = idx
	case "prev_close", "prevclose":
		c.prevClose = idx
	case "symbol", "ticker":
		c.symbol = idx
	}
}

func isBlankRecord(rec []string) bool {
	for _, cell := range rec {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}

func hasNullOHLCVCell(rec []string, cols ohlcvCols) bool {
	for _, idx := range [5]int{cols.open, cols.high, cols.low, cols.close, cols.volume} {
		if strings.EqualFold(strings.TrimSpace(rec[idx]), "null") {
			return true
		}
	}
	return false
}

func readOHLCVRows(cr *csv.Reader, opts barLoadOpts) ([]stampedBar, error) {
	var rows []stampedBar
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
		if len(rec) <= opts.cols.maxCol {
			return nil, fmt.Errorf("%w: line %d: expected %d columns, got %d", ErrInvalidCSV, lineNo, opts.cols.maxCol+1, len(rec))
		}
		if opts.skipNull && hasNullOHLCVCell(rec, opts.cols) {
			continue
		}
		row, err := parseOHLCVRow(rec, opts)
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrInvalidCSV, lineNo, err)
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no OHLCV rows found", ErrInvalidCSV)
	}
	return rows, nil
}

func parseOHLCVRow(rec []string, opts barLoadOpts) (stampedBar, error) {
	sym, err := resolveRowSymbol(rec, opts.cols.symbol, opts.defaultSym)
	if err != nil {
		return stampedBar{}, err
	}
	stamp, err := parseRowStamp(rec[opts.cols.date], opts.cal)
	if err != nil {
		return stampedBar{}, err
	}
	bar, err := parseRowBarValues(rec, opts, sym, stamp.written)
	if err != nil {
		return stampedBar{}, err
	}
	return stampedBar{stamp: stamp, bar: bar}, nil
}

func resolveRowSymbol(rec []string, symCol int, defaultSym string) (string, error) {
	if symCol < 0 {
		return defaultSym, nil
	}
	cell := strings.TrimSpace(rec[symCol])
	if cell == "" {
		if defaultSym == "" {
			return "", fmt.Errorf("empty symbol column")
		}
		return defaultSym, nil
	}
	sym, err := ValidateSymbol(cell)
	if err != nil {
		return "", err
	}
	if defaultSym != "" && sym != defaultSym {
		return "", fmt.Errorf("row symbol %q mismatches %q", sym, defaultSym)
	}
	return sym, nil
}

func parseRowBarValues(rec []string, opts barLoadOpts, sym string, day timeline.Date) (timeline.BarPayload, error) {
	var prices [4]fixed.Int128
	for i, c := range [4]int{opts.cols.open, opts.cols.high, opts.cols.low, opts.cols.close} {
		p, err := parseDecimalStrict(rec[c])
		if err != nil {
			return timeline.BarPayload{}, err
		}
		prices[i] = p
	}
	vol, err := parseDecimalStrict(rec[opts.cols.volume])
	if err != nil {
		return timeline.BarPayload{}, err
	}
	var prevClose fixed.Int128
	if opts.cols.prevClose >= 0 && strings.TrimSpace(rec[opts.cols.prevClose]) != "" {
		if prevClose, err = parseDecimalStrict(rec[opts.cols.prevClose]); err != nil {
			return timeline.BarPayload{}, err
		}
	}
	var flags uint16
	if prices[0].IsZero() || vol.IsZero() {
		flags |= timeline.FactFlagBarHalted
	} else if opts.verifiedRaw {
		flags |= timeline.FactFlagBarVerifiedRaw
	}
	bar := timeline.BarPayload{
		Symbol: sym, Date: day, Open: prices[0], High: prices[1], Low: prices[2], Close: prices[3],
		PrevClose: prevClose, Volume: vol, Flags: flags,
	}
	if !isValidBarOHLC(bar) {
		return timeline.BarPayload{}, fmt.Errorf("invalid OHLC bounds for %s on %s", sym, day.ISO())
	}
	return bar, nil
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
