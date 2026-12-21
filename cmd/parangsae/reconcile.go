package main

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"parangsae/internal/broker/kis"
	"parangsae/internal/fixed"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

const maxKRXRawCSVBytes int64 = 64 << 20

var ErrSurvivorshipGap = errors.New("collect: missing verified raw bars for event symbol")

type DelistInfo struct {
	IsDelisted   bool
	DelistDate   timeline.Date
	CashPerShare fixed.Price
}

func isBarOHLCValid(o, h, l, c fixed.Price) bool {
	return !o.IsZero() &&
		!h.IsZero() &&
		!l.IsZero() &&
		!c.IsZero() &&
		l.Ticks() <= o.Ticks() &&
		o.Ticks() <= h.Ticks() &&
		l.Ticks() <= c.Ticks() &&
		c.Ticks() <= h.Ticks()
}

func isBarOnKRXTickGrid(o, h, l, c fixed.Price, market instrument.Market, dt timeline.Date) bool {
	return instrument.IsOnKRXTickGrid(o, market, dt) &&
		instrument.IsOnKRXTickGrid(h, market, dt) &&
		instrument.IsOnKRXTickGrid(l, market, dt) &&
		instrument.IsOnKRXTickGrid(c, market, dt)
}

func parseCSVDate(raw string) (timeline.Date, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return timeline.Date{}, timeline.ErrInvalidDate
	}
	if dt, err := timeline.ParseDate(s); err == nil {
		return dt, nil
	}
	normalized := strings.NewReplacer("/", "-", ".", "-").Replace(s)
	parts := strings.Split(normalized, "-")
	if len(parts) != 3 {
		return timeline.Date{}, fmt.Errorf("%w: %q", timeline.ErrInvalidDate, raw)
	}
	y, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	d, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || y < 1990 || y > 2100 || m < 1 || m > 12 || d < 1 || d > 31 {
		return timeline.Date{}, fmt.Errorf("%w: %q", timeline.ErrInvalidDate, raw)
	}
	dt := timeline.MakeDate(y, time.Month(m), d)
	if dt.Year() != y || int(dt.Month()) != m || dt.Day() != d {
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

func LoadKRXRawCSV(path, symbol string, market instrument.Market, fromDate, toDate timeline.Date) ([]pit.MarketBar, error) {
	if err := opendart.ValidateKRXSymbol(symbol); err != nil {
		return nil, err
	}
	if market != instrument.MarketKRXKOSPI && market != instrument.MarketKRXKOSDAQ {
		return nil, fmt.Errorf("%w: %d", instrument.ErrInvalidMarket, market)
	}
	if fromDate.IsZero() || toDate.IsZero() || fromDate.After(toDate) {
		return nil, fmt.Errorf("krx csv %s: invalid date range %s..%s", symbol, fromDate.ISO(), toDate.ISO())
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rawBytes, err := io.ReadAll(io.LimitReader(f, maxKRXRawCSVBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(rawBytes)) > maxKRXRawCSVBytes {
		return nil, fmt.Errorf("krx csv %s: exceeds size limit", path)
	}
	rawBytes = bytes.TrimPrefix(rawBytes, []byte{0xEF, 0xBB, 0xBF})

	var csvText string
	if utf8.Valid(rawBytes) {
		csvText = string(rawBytes)
	} else {
		csvText = opendart.DecodeCP949(rawBytes)
	}

	cr := csv.NewReader(strings.NewReader(csvText))
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = false

	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("krx csv %s header: %w", path, err)
	}
	colIdx := map[string]int{
		"date":   -1,
		"open":   -1,
		"high":   -1,
		"low":    -1,
		"close":  -1,
		"volume": -1,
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
			return nil, fmt.Errorf("krx csv %s: missing required column %q", path, name)
		}
		if idx > maxCol {
			maxCol = idx
		}
	}

	type rawCSVRow struct {
		date   timeline.Date
		open   fixed.Price
		high   fixed.Price
		low    fixed.Price
		close  fixed.Price
		volume fixed.Qty
	}
	byDate := make(map[int]rawCSVRow)
	lineNo := 1
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		lineNo++
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d: %w", path, lineNo, err)
		}
		allBlank := true
		for _, cell := range rec {
			if strings.TrimSpace(cell) != "" {
				allBlank = false
				break
			}
		}
		if allBlank {
			continue
		}
		if len(rec) <= maxCol {
			return nil, fmt.Errorf("krx csv %s line %d: expected at least %d columns, got %d", path, lineNo, maxCol+1, len(rec))
		}
		dt, err := parseCSVDate(rec[colIdx["date"]])
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d date: %w", path, lineNo, err)
		}
		vo, err := parseCSVUnsignedInt(rec[colIdx["open"]])
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d open: %w", path, lineNo, err)
		}
		vh, err := parseCSVUnsignedInt(rec[colIdx["high"]])
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d high: %w", path, lineNo, err)
		}
		vl, err := parseCSVUnsignedInt(rec[colIdx["low"]])
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d low: %w", path, lineNo, err)
		}
		vc, err := parseCSVUnsignedInt(rec[colIdx["close"]])
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d close: %w", path, lineNo, err)
		}
		vv, err := parseCSVUnsignedInt(rec[colIdx["volume"]])
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d volume: %w", path, lineNo, err)
		}
		po, err := fixed.PriceFromInt(vo)
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d open: %w", path, lineNo, err)
		}
		ph, err := fixed.PriceFromInt(vh)
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d high: %w", path, lineNo, err)
		}
		pl, err := fixed.PriceFromInt(vl)
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d low: %w", path, lineNo, err)
		}
		pc, err := fixed.PriceFromInt(vc)
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d close: %w", path, lineNo, err)
		}
		qv, err := fixed.QtyFromInt(vv)
		if err != nil {
			return nil, fmt.Errorf("krx csv %s line %d volume: %w", path, lineNo, err)
		}
		isHalted := po.IsZero() || qv.IsZero()
		if !isHalted && !isBarOHLCValid(po, ph, pl, pc) {
			return nil, fmt.Errorf("krx csv %s line %d (%s): invalid OHLC bounds", path, lineNo, dt.ISO())
		}
		parsed := rawCSVRow{
			date:   dt,
			open:   po,
			high:   ph,
			low:    pl,
			close:  pc,
			volume: qv,
		}
		k := dt.Int()
		if prev, exists := byDate[k]; exists {
			if prev != parsed {
				return nil, fmt.Errorf("krx csv %s line %d (%s): conflicting duplicate date", path, lineNo, dt.ISO())
			}
		} else {
			byDate[k] = parsed
		}
	}

	keys := make([]int, 0, len(byDate))
	for k := range byDate {
		keys = append(keys, k)
	}
	sort.Ints(keys)

	var prevClose fixed.Price
	out := make([]pit.MarketBar, 0, len(keys))
	for _, k := range keys {
		row := byDate[k]
		if row.date.After(toDate) {
			continue
		}
		if row.date.Before(fromDate) {
			if !row.close.IsZero() {
				prevClose = row.close
			}
			continue
		}
		isHalted := row.open.IsZero() || row.volume.IsZero()
		verified := !isHalted && isBarOnKRXTickGrid(row.open, row.high, row.low, row.close, market, row.date)
		out = append(out, pit.MarketBar{
			Date:        row.date,
			Symbol:      symbol,
			Market:      market,
			RawOpen:     row.open,
			RawHigh:     row.high,
			RawLow:      row.low,
			RawClose:    row.close,
			PrevClose:   prevClose,
			Volume:      row.volume,
			IsHalted:    isHalted,
			VerifiedRaw: verified,
		})
		if !row.close.IsZero() {
			prevClose = row.close
		}
	}
	return out, nil
}

type splitRatio struct {
	num int64
	den int64
}

func gcdInt64(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	if a < 0 {
		return -a
	}
	return a
}

func combineSplitChains(chain []splitRatio, num, den int64) []splitRatio {
	g := gcdInt64(num, den)
	if g > 1 {
		num /= g
		den /= g
	}
	if len(chain) == 0 {
		return []splitRatio{{num: num, den: den}}
	}
	last := chain[len(chain)-1]
	g1 := gcdInt64(last.num, den)
	g2 := gcdInt64(num, last.den)
	n1 := last.num / g1
	d1 := den / g1
	n2 := num / g2
	d2 := last.den / g2
	prodNum, err1 := fixed.CheckedMul(n1, n2)
	prodDen, err2 := fixed.CheckedMul(d2, d1)
	if err1 == nil && err2 == nil && prodNum > 0 && prodDen > 0 {
		chain[len(chain)-1] = splitRatio{num: prodNum, den: prodDen}
		return chain
	}
	return append(chain, splitRatio{num: num, den: den})
}

func applySplitChainToPrice(px fixed.Price, chain []splitRatio) (fixed.Price, error) {
	cur := px.Ticks()
	for _, r := range chain {
		next, err := fixed.MulDivTrunc(cur, r.num, r.den)
		if err != nil {
			return fixed.Price{}, err
		}
		cur = next
	}
	return fixed.NewPrice(cur)
}

func adjustPrevCloseForSplit(prevClose fixed.Price, split *opendart.CorpActionEvent) fixed.Price {
	if prevClose.IsZero() || split == nil || split.Num <= 0 || split.Den <= 0 {
		return prevClose
	}
	adjTicks, err := fixed.MulDivTrunc(prevClose.Ticks(), split.Den, split.Num)
	if err != nil || adjTicks <= 0 {
		return prevClose
	}
	adjPx, err := fixed.NewPrice(adjTicks)
	if err != nil {
		return prevClose
	}
	return adjPx
}

func roundKRXSplitBasePrice(prevClose fixed.Price, num, den int64, market instrument.Market, dt timeline.Date) (fixed.Price, bool) {
	if prevClose.Ticks() <= 0 || num <= 0 || den <= 0 {
		return fixed.Price{}, false
	}
	numTicks := new(big.Int).Mul(big.NewInt(prevClose.Ticks()), big.NewInt(den))
	denomTicks := new(big.Int).Mul(big.NewInt(num), big.NewInt(fixed.Scale))
	floorWonBig := new(big.Int).Quo(numTicks, denomTicks)
	if !floorWonBig.IsInt64() {
		return fixed.Price{}, false
	}
	roundStep := func(step int64) (int64, bool) {
		if step <= 0 {
			return 0, false
		}
		bigStep := big.NewInt(step)
		bStep := new(big.Int).Mul(denomTicks, bigStep)
		twoBStep := new(big.Int).Lsh(bStep, 1)
		twoA := new(big.Int).Lsh(numTicks, 1)
		twoA.Add(twoA, bStep)
		q := new(big.Int).Quo(twoA, twoBStep)
		q.Mul(q, bigStep)
		if !q.IsInt64() {
			return 0, false
		}
		v := q.Int64()
		if v < 1 {
			v = 1
		}
		return v, true
	}
	step1 := instrument.KRXTickSizeWon(floorWonBig.Int64(), market, dt)
	roundedWon, ok := roundStep(step1)
	if !ok {
		return fixed.Price{}, false
	}
	step2 := instrument.KRXTickSizeWon(roundedWon, market, dt)
	if step2 != step1 && roundedWon%step2 != 0 {
		roundedWon, ok = roundStep(step2)
		if !ok {
			return fixed.Price{}, false
		}
	}
	px, err := fixed.PriceFromInt(roundedWon)
	if err != nil {
		return fixed.Price{}, false
	}
	return px, true
}

func adjustPrevCloseForCorpActions(prevClose fixed.Price, splits []*opendart.CorpActionEvent, rights *opendart.CorpActionEvent, market instrument.Market, dt timeline.Date) fixed.Price {
	if prevClose.IsZero() {
		return prevClose
	}
	for _, split := range splits {
		if split != nil && split.Num > 0 && split.Den > 0 {
			if basePx, ok := roundKRXSplitBasePrice(prevClose, split.Num, split.Den, market, dt); ok {
				prevClose = basePx
			} else {
				prevClose = adjustPrevCloseForSplit(prevClose, split)
			}
		}
	}
	if rights != nil && rights.CashPerShare.Ticks() > 0 && rights.Num > 0 && rights.Den > 0 {
		if terpBase, ok := instrument.KRXExRightsBasePrice(prevClose, rights.CashPerShare, rights.Num, rights.Den, market, dt); ok {
			prevClose = terpBase
		}
	}
	return prevClose
}

func detectUnfiledKISParSplit(prev, cur kis.DualDailyBar, market instrument.Market) (int64, int64, fixed.Price, bool) {
	prevHalted := prev.Bar.IsHalted || prev.Bar.RawOpen.IsZero() || prev.Bar.Volume.IsZero()
	curHalted := cur.Bar.IsHalted || cur.Bar.RawOpen.IsZero() || cur.Bar.Volume.IsZero()
	if prevHalted || curHalted {
		return 0, 0, fixed.Price{}, false
	}
	prevRaw := prev.Bar.RawClose.Ticks()
	curRaw := cur.Bar.RawClose.Ticks()
	prevAdj := prev.AdjClose.Ticks()
	curAdj := cur.AdjClose.Ticks()
	if prevRaw <= 0 || curRaw <= 0 || prevAdj <= 0 || curAdj <= 0 {
		return 0, 0, fixed.Price{}, false
	}
	bigPrevRaw := big.NewInt(prevRaw)
	bigCurRaw := big.NewInt(curRaw)
	bigPrevAdj := big.NewInt(prevAdj)
	bigCurAdj := big.NewInt(curAdj)

	adjDiff := new(big.Int).Abs(new(big.Int).Sub(bigCurAdj, bigPrevAdj))
	if new(big.Int).Mul(adjDiff, big.NewInt(100)).Cmp(new(big.Int).Mul(bigPrevAdj, big.NewInt(35))) > 0 {
		return 0, 0, fixed.Price{}, false
	}

	rawDiff := new(big.Int).Abs(new(big.Int).Sub(bigCurRaw, bigPrevRaw))
	minRaw := bigPrevRaw
	if curRaw < prevRaw {
		minRaw = bigCurRaw
	}
	if new(big.Int).Mul(rawDiff, big.NewInt(100)).Cmp(new(big.Int).Mul(minRaw, big.NewInt(40))) < 0 {
		return 0, 0, fixed.Price{}, false
	}

	lhs := new(big.Int).Mul(bigPrevRaw, bigCurAdj)
	rhs := new(big.Int).Mul(bigCurRaw, bigPrevAdj)
	var candNum, candDen int64
	switch lhs.Cmp(rhs) {
	case 1:
		twoLHS := new(big.Int).Lsh(lhs, 1)
		twoLHS.Add(twoLHS, rhs)
		twoRHS := new(big.Int).Lsh(rhs, 1)
		q := new(big.Int).Quo(twoLHS, twoRHS)
		if !q.IsInt64() {
			return 0, 0, fixed.Price{}, false
		}
		n := q.Int64()
		if n < 2 || n > 1000 {
			return 0, 0, fixed.Price{}, false
		}
		candNum = n
		candDen = 1
	case -1:
		twoRHS := new(big.Int).Lsh(rhs, 1)
		twoRHS.Add(twoRHS, lhs)
		twoLHS := new(big.Int).Lsh(lhs, 1)
		q := new(big.Int).Quo(twoRHS, twoLHS)
		if !q.IsInt64() {
			return 0, 0, fixed.Price{}, false
		}
		d := q.Int64()
		if d < 2 || d > 1000 {
			return 0, 0, fixed.Price{}, false
		}
		candNum = 1
		candDen = d
	default:
		return 0, 0, fixed.Price{}, false
	}

	basePrev, ok := roundKRXSplitBasePrice(prev.Bar.RawClose, candNum, candDen, market, cur.Bar.Date)
	if !ok {
		return 0, 0, fixed.Price{}, false
	}
	bigBase := big.NewInt(basePrev.Ticks())
	twoExpectedNum := new(big.Int).Lsh(new(big.Int).Mul(bigBase, bigCurAdj), 1)
	twoExpectedNum.Add(twoExpectedNum, bigPrevAdj)
	expectedCurTicks := new(big.Int).Quo(twoExpectedNum, new(big.Int).Lsh(bigPrevAdj, 1))
	diffTicks := new(big.Int).Abs(new(big.Int).Sub(bigCurRaw, expectedCurTicks))

	twoTickStepTicks := 2 * instrument.KRXTickSizeWon(curRaw/fixed.Scale, market, cur.Bar.Date) * fixed.Scale
	within2Ticks := diffTicks.Cmp(big.NewInt(twoTickStepTicks)) <= 0

	relNum := new(big.Int).Abs(new(big.Int).Sub(
		new(big.Int).Mul(bigCurRaw, bigPrevAdj),
		new(big.Int).Mul(bigBase, bigCurAdj),
	))
	relNum.Mul(relNum, big.NewInt(100))
	relDen := new(big.Int).Mul(bigBase, bigCurAdj)
	within1Pct := relNum.Cmp(relDen) <= 0

	if !within2Ticks && !within1Pct {
		return 0, 0, fixed.Price{}, false
	}
	return candNum, candDen, basePrev, true
}

func sameMarketBarOHLCV(a, b pit.MarketBar) bool {
	ah := a.IsHalted || a.RawOpen.IsZero() || a.Volume.IsZero()
	bh := b.IsHalted || b.RawOpen.IsZero() || b.Volume.IsZero()
	return a.RawOpen == b.RawOpen &&
		a.RawHigh == b.RawHigh &&
		a.RawLow == b.RawLow &&
		a.RawClose == b.RawClose &&
		a.Volume == b.Volume &&
		ah == bh
}

func dedupAndSortMarketBars(symbol string, in []pit.MarketBar) ([]pit.MarketBar, error) {
	byDate := make(map[int]pit.MarketBar, len(in))
	out := make([]pit.MarketBar, 0, len(in))
	for _, b := range in {
		if b.Date.IsZero() {
			return nil, fmt.Errorf("reconcile %s: bar has zero date", symbol)
		}
		k := b.Date.Int()
		if prev, exists := byDate[k]; exists {
			if !sameMarketBarOHLCV(prev, b) {
				return nil, fmt.Errorf("reconcile %s: conflicting duplicate bar on %s", symbol, b.Date.ISO())
			}
			continue
		}
		byDate[k] = b
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Date.Int() < out[j].Date.Int()
	})
	return out, nil
}

func dedupAndSortKISDualBars(symbol string, in []kis.DualDailyBar) ([]kis.DualDailyBar, error) {
	byDate := make(map[int]kis.DualDailyBar, len(in))
	out := make([]kis.DualDailyBar, 0, len(in))
	for _, db := range in {
		if db.Bar.Date.IsZero() {
			return nil, fmt.Errorf("reconcile %s: kis bar has zero date", symbol)
		}
		k := db.Bar.Date.Int()
		if prev, exists := byDate[k]; exists {
			if !sameMarketBarOHLCV(prev.Bar, db.Bar) || prev.AdjClose != db.AdjClose {
				return nil, fmt.Errorf("reconcile %s: conflicting duplicate kis bar on %s", symbol, db.Bar.Date.ISO())
			}
			continue
		}
		byDate[k] = db
		out = append(out, db)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Bar.Date.Int() < out[j].Bar.Date.Int()
	})
	return out, nil
}

func ReconcileSymbolTimeline(
	symbol string,
	market instrument.Market,
	fromDate, toDate timeline.Date,
	kisDualBars []kis.DualDailyBar,
	krxRawBars []pit.MarketBar,
	fchartBars []pit.MarketBar,
	dartActions []opendart.CorpActionEvent,
	dartActionsOK bool,
	delist DelistInfo,
) ([]pit.MarketBar, []StreamRecord, error) {
	if err := opendart.ValidateKRXSymbol(symbol); err != nil {
		return nil, nil, err
	}
	if market != instrument.MarketKRXKOSPI && market != instrument.MarketKRXKOSDAQ {
		return nil, nil, fmt.Errorf("%w: %d", instrument.ErrInvalidMarket, market)
	}
	if fromDate.IsZero() || toDate.IsZero() || fromDate.After(toDate) {
		return nil, nil, fmt.Errorf("reconcile %s: invalid date range %s..%s", symbol, fromDate.ISO(), toDate.ISO())
	}
	if _, err := FormatMarket(market); err != nil {
		return nil, nil, err
	}

	sortCorpActionEvents := func(evs []opendart.CorpActionEvent) {
		sort.SliceStable(evs, func(i, j int) bool {
			if evs[i].EffectiveDate.Int() != evs[j].EffectiveDate.Int() {
				return evs[i].EffectiveDate.Int() < evs[j].EffectiveDate.Int()
			}
			if evs[i].Kind != evs[j].Kind {
				return evs[i].Kind < evs[j].Kind
			}
			return evs[i].RceptNo < evs[j].RceptNo
		})
	}

	sortedActions := make([]opendart.CorpActionEvent, len(dartActions))
	copy(sortedActions, dartActions)
	sortCorpActionEvents(sortedActions)

	splitOnDate := make(map[int][]*opendart.CorpActionEvent)
	rightsOnDate := make(map[int]*opendart.CorpActionEvent)
	for i := range sortedActions {
		ev := &sortedActions[i]
		switch ev.Kind {
		case opendart.ActionSplit:
			if ev.Num <= 0 || ev.Den <= 0 {
				return nil, nil, fmt.Errorf("reconcile %s: invalid split ratio %d/%d on %s", symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
			}
			splitOnDate[ev.EffectiveDate.Int()] = append(splitOnDate[ev.EffectiveDate.Int()], ev)
		case opendart.ActionRightsIssue:
			if ev.Num <= 0 || ev.Den <= 0 {
				return nil, nil, fmt.Errorf("reconcile %s: invalid rights ratio %d/%d on %s", symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
			}
			rightsOnDate[ev.EffectiveDate.Int()] = ev
		case opendart.ActionDelist:
			if !ev.EffectiveDate.After(toDate) && !delist.IsDelisted {
				delist.IsDelisted = true
				delist.DelistDate = ev.EffectiveDate
				if delist.CashPerShare.IsZero() {
					delist.CashPerShare = ev.CashPerShare
				}
			}
		}
	}

	var outBars []pit.MarketBar
	var synthesizedSplits []opendart.CorpActionEvent
	usedTier3FChart := false

	switch {
	case len(kisDualBars) > 0:
		src, err := dedupAndSortKISDualBars(symbol, kisDualBars)
		if err != nil {
			return nil, nil, err
		}
		var prevClose fixed.Price
		var prevDual kis.DualDailyBar
		hasPrevDual := false
		outBars = make([]pit.MarketBar, 0, len(src))
		for _, db := range src {
			b := db.Bar
			if b.Date.After(toDate) {
				continue
			}
			if b.Date.Before(fromDate) {
				preHalted := b.IsHalted || b.RawOpen.IsZero() || b.Volume.IsZero()
				if !b.RawClose.IsZero() {
					prevClose = b.RawClose
					if !preHalted {
						prevDual = db
						hasPrevDual = true
					}
				}
				continue
			}
			b.Symbol = symbol
			b.Market = market
			isHalted := b.IsHalted || b.RawOpen.IsZero() || b.Volume.IsZero()
			b.IsHalted = isHalted
			if !isHalted && !isBarOHLCValid(b.RawOpen, b.RawHigh, b.RawLow, b.RawClose) {
				return nil, nil, fmt.Errorf("reconcile kis %s %s: invalid OHLC bounds", symbol, b.Date.ISO())
			}
			dateKey := b.Date.Int()
			effPrev := prevClose
			if effPrev.IsZero() {
				effPrev = b.PrevClose
			}
			if hasPrevDual && len(splitOnDate[dateKey]) == 0 && rightsOnDate[dateKey] == nil {
				if sNum, sDen, basePrev, detected := detectUnfiledKISParSplit(prevDual, kis.DualDailyBar{Bar: b, AdjClose: db.AdjClose}, market); detected {
					b.PrevClose = basePrev
					synthesizedSplits = append(synthesizedSplits, opendart.CorpActionEvent{
						StockCode:     symbol,
						Kind:          opendart.ActionSplit,
						EffectiveDate: b.Date,
						Num:           sNum,
						Den:           sDen,
					})
				} else {
					b.PrevClose = adjustPrevCloseForCorpActions(effPrev, splitOnDate[dateKey], rightsOnDate[dateKey], market, b.Date)
				}
			} else {
				b.PrevClose = adjustPrevCloseForCorpActions(effPrev, splitOnDate[dateKey], rightsOnDate[dateKey], market, b.Date)
			}
			b.VerifiedRaw = b.VerifiedRaw && !isHalted && isBarOnKRXTickGrid(b.RawOpen, b.RawHigh, b.RawLow, b.RawClose, market, b.Date)
			outBars = append(outBars, b)
			if !b.RawClose.IsZero() {
				prevClose = b.RawClose
				if !isHalted {
					prevDual = kis.DualDailyBar{Bar: b, AdjClose: db.AdjClose}
					hasPrevDual = true
				}
			}
		}

	case len(krxRawBars) > 0:
		src, err := dedupAndSortMarketBars(symbol, krxRawBars)
		if err != nil {
			return nil, nil, err
		}
		var prevClose fixed.Price
		outBars = make([]pit.MarketBar, 0, len(src))
		for _, b := range src {
			if b.Date.After(toDate) {
				continue
			}
			if b.Date.Before(fromDate) {
				if !b.RawClose.IsZero() {
					prevClose = b.RawClose
				}
				continue
			}
			b.Symbol = symbol
			b.Market = market
			isHalted := b.IsHalted || b.RawOpen.IsZero() || b.Volume.IsZero()
			b.IsHalted = isHalted
			if !isHalted && !isBarOHLCValid(b.RawOpen, b.RawHigh, b.RawLow, b.RawClose) {
				return nil, nil, fmt.Errorf("reconcile krx raw %s %s: invalid OHLC bounds", symbol, b.Date.ISO())
			}
			dateKey := b.Date.Int()
			effPrev := prevClose
			if effPrev.IsZero() {
				effPrev = b.PrevClose
			}
			b.PrevClose = adjustPrevCloseForCorpActions(effPrev, splitOnDate[dateKey], rightsOnDate[dateKey], market, b.Date)
			b.VerifiedRaw = !isHalted && isBarOnKRXTickGrid(b.RawOpen, b.RawHigh, b.RawLow, b.RawClose, market, b.Date)
			outBars = append(outBars, b)
			if !b.RawClose.IsZero() {
				prevClose = b.RawClose
			}
		}

	case len(fchartBars) > 0:
		usedTier3FChart = true
		_ = dartActionsOK
		src, err := dedupAndSortMarketBars(symbol, fchartBars)
		if err != nil {
			return nil, nil, err
		}
		var activeSplits []opendart.CorpActionEvent
		for _, ev := range sortedActions {
			if ev.Kind == opendart.ActionSplit {
				activeSplits = append(activeSplits, ev)
			}
		}
		sort.SliceStable(activeSplits, func(i, j int) bool {
			return activeSplits[i].EffectiveDate.Int() > activeSplits[j].EffectiveDate.Int()
		})

		var chain []splitRatio
		splitIdx := 0
		for i := len(src) - 1; i >= 0; i-- {
			b := &src[i]
			for splitIdx < len(activeSplits) && b.Date.Before(activeSplits[splitIdx].EffectiveDate) {
				chain = combineSplitChains(chain, activeSplits[splitIdx].Num, activeSplits[splitIdx].Den)
				splitIdx++
			}
			b.Symbol = symbol
			b.Market = market
			isHalted := b.IsHalted || b.RawOpen.IsZero() || b.Volume.IsZero()
			b.IsHalted = isHalted
			if !isHalted && len(chain) > 0 {
				var err error
				b.RawOpen, err = applySplitChainToPrice(b.RawOpen, chain)
				if err != nil {
					return nil, nil, err
				}
				b.RawHigh, err = applySplitChainToPrice(b.RawHigh, chain)
				if err != nil {
					return nil, nil, err
				}
				b.RawLow, err = applySplitChainToPrice(b.RawLow, chain)
				if err != nil {
					return nil, nil, err
				}
				b.RawClose, err = applySplitChainToPrice(b.RawClose, chain)
				if err != nil {
					return nil, nil, err
				}
			}
			if !isHalted && !isBarOHLCValid(b.RawOpen, b.RawHigh, b.RawLow, b.RawClose) {
				return nil, nil, fmt.Errorf("reconcile fchart %s %s: invalid reconstructed OHLC bounds", symbol, b.Date.ISO())
			}
		}

		var prevClose fixed.Price
		outBars = make([]pit.MarketBar, 0, len(src))
		for _, b := range src {
			if b.Date.After(toDate) {
				continue
			}
			if b.Date.Before(fromDate) {
				if !b.RawClose.IsZero() {
					prevClose = b.RawClose
				}
				continue
			}
			adjPrev := prevClose
			for _, sp := range splitOnDate[b.Date.Int()] {
				adjPrev = adjustPrevCloseForSplit(adjPrev, sp)
			}
			b.PrevClose = adjPrev
			b.VerifiedRaw = false
			outBars = append(outBars, b)
			if !b.RawClose.IsZero() {
				prevClose = b.RawClose
			}
		}
	}

	if len(synthesizedSplits) > 0 {
		sortedActions = append(sortedActions, synthesizedSplits...)
		sortCorpActionEvents(sortedActions)
	}

	var effectiveDelistDate timeline.Date
	if delist.IsDelisted {
		if !delist.DelistDate.IsZero() {
			effectiveDelistDate = delist.DelistDate
			for i := range outBars {
				if !outBars[i].Date.Before(delist.DelistDate) {
					outBars[i].IsDelisted = true
					outBars[i].VerifiedRaw = false
				}
			}
		} else {
			var tLast timeline.Date
			for i := range outBars {
				b := outBars[i]
				if !b.IsDelisted && !b.IsHalted {
					tLast = b.Date
				}
			}
			for i := range outBars {
				if tLast.IsZero() || outBars[i].Date.After(tLast) {
					outBars[i].IsDelisted = true
					outBars[i].VerifiedRaw = false
				}
			}
			if !tLast.IsZero() {
				effectiveDelistDate = instrument.AddKRXTradingDays(tLast, 1)
			}
		}
	}

	var corpRecords []StreamRecord
	for _, ev := range sortedActions {
		if ev.EffectiveDate.Before(fromDate) || ev.EffectiveDate.After(toDate) {
			continue
		}
		if !effectiveDelistDate.IsZero() && !ev.EffectiveDate.Before(effectiveDelistDate) {
			continue
		}
		switch ev.Kind {
		case opendart.ActionSplit:
			cilPx := ev.CashPerShare
			if cilPx.IsZero() {
				for _, b := range outBars {
					if !b.Date.Before(ev.EffectiveDate) && !b.IsDelisted && !b.RawOpen.IsZero() {
						cilPx = b.RawOpen
						break
					}
				}
			}
			rec, err := corpActionToStreamRecord(ledger.CorpAction{
				Date:         ev.EffectiveDate,
				Symbol:       symbol,
				Kind:         ledger.CorpSplit,
				Num:          ev.Num,
				Den:          ev.Den,
				CashPerShare: cilPx,
			}, market)
			if err != nil {
				return nil, nil, err
			}
			corpRecords = append(corpRecords, rec)
		case opendart.ActionRightsIssue:
			if ev.Num <= 0 || ev.Den <= 0 {
				return nil, nil, fmt.Errorf("reconcile %s: invalid rights ratio %d/%d on %s", symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
			}
			if usedTier3FChart {
				continue
			}
			rec, err := corpActionToStreamRecord(ledger.CorpAction{
				Date:              ev.EffectiveDate,
				Symbol:            symbol,
				Kind:              ledger.CorpRightsEntitlement,
				Num:               ev.Num,
				Den:               ev.Den,
				CashPerShare:      ev.CashPerShare,
				EntitlementSymbol: symbol + ".RT",
			}, market)
			if err != nil {
				return nil, nil, err
			}
			corpRecords = append(corpRecords, rec)
		}
	}

	if delist.IsDelisted && !effectiveDelistDate.IsZero() && !effectiveDelistDate.Before(fromDate) && !effectiveDelistDate.After(toDate) {
		rec, err := corpActionToStreamRecord(ledger.CorpAction{
			Date:         effectiveDelistDate,
			Symbol:       symbol,
			Kind:         ledger.CorpDelist,
			CashPerShare: delist.CashPerShare,
		}, market)
		if err != nil {
			return nil, nil, err
		}
		corpRecords = append(corpRecords, rec)
	}

	return outBars, corpRecords, nil
}
