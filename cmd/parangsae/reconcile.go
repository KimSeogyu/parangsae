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

	"parangsae/internal/fixed"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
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
			AdjClose:    row.close,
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

func copySortedBars(in []pit.MarketBar) []pit.MarketBar {
	cp := make([]pit.MarketBar, len(in))
	copy(cp, in)
	sort.SliceStable(cp, func(i, j int) bool {
		return cp[i].Date.Int() < cp[j].Date.Int()
	})
	return cp
}

func ReconcileSymbolTimeline(
	symbol string,
	market instrument.Market,
	fromDate, toDate timeline.Date,
	kisBars []pit.MarketBar,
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
	marketStr, err := FormatMarket(market)
	if err != nil {
		return nil, nil, err
	}

	sortedActions := make([]opendart.CorpActionEvent, len(dartActions))
	copy(sortedActions, dartActions)
	sort.SliceStable(sortedActions, func(i, j int) bool {
		if sortedActions[i].EffectiveDate.Int() != sortedActions[j].EffectiveDate.Int() {
			return sortedActions[i].EffectiveDate.Int() < sortedActions[j].EffectiveDate.Int()
		}
		if sortedActions[i].Kind != sortedActions[j].Kind {
			return sortedActions[i].Kind < sortedActions[j].Kind
		}
		return sortedActions[i].RceptNo < sortedActions[j].RceptNo
	})

	splitOnDate := make(map[int]*opendart.CorpActionEvent)
	for i := range sortedActions {
		ev := &sortedActions[i]
		if ev.Kind == opendart.ActionSplit {
			if ev.Num <= 0 || ev.Den <= 0 {
				return nil, nil, fmt.Errorf("reconcile %s: invalid split ratio %d/%d on %s", symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
			}
			splitOnDate[ev.EffectiveDate.Int()] = ev
		} else if ev.Kind == opendart.ActionDelist && !ev.EffectiveDate.After(toDate) && !delist.IsDelisted {
			delist.IsDelisted = true
			delist.DelistDate = ev.EffectiveDate
			if delist.CashPerShare.IsZero() {
				delist.CashPerShare = ev.CashPerShare
			}
		}
	}

	var outBars []pit.MarketBar
	switch {
	case len(kisBars) > 0:
		src := copySortedBars(kisBars)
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
				return nil, nil, fmt.Errorf("reconcile kis %s %s: invalid OHLC bounds", symbol, b.Date.ISO())
			}
			effPrev := prevClose
			if effPrev.IsZero() {
				effPrev = b.PrevClose
			}
			b.PrevClose = adjustPrevCloseForSplit(effPrev, splitOnDate[b.Date.Int()])
			b.VerifiedRaw = b.VerifiedRaw && !isHalted && isBarOnKRXTickGrid(b.RawOpen, b.RawHigh, b.RawLow, b.RawClose, market, b.Date)
			outBars = append(outBars, b)
			if !b.RawClose.IsZero() {
				prevClose = b.RawClose
			}
		}

	case len(krxRawBars) > 0:
		src := copySortedBars(krxRawBars)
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
			effPrev := prevClose
			if effPrev.IsZero() {
				effPrev = b.PrevClose
			}
			b.PrevClose = adjustPrevCloseForSplit(effPrev, splitOnDate[b.Date.Int()])
			b.VerifiedRaw = !isHalted && isBarOnKRXTickGrid(b.RawOpen, b.RawHigh, b.RawLow, b.RawClose, market, b.Date)
			outBars = append(outBars, b)
			if !b.RawClose.IsZero() {
				prevClose = b.RawClose
			}
		}

	case len(fchartBars) > 0:
		src := copySortedBars(fchartBars)
		finalBarDate := src[len(src)-1].Date
		var activeSplits []opendart.CorpActionEvent
		for _, ev := range sortedActions {
			if ev.Kind == opendart.ActionSplit && !ev.EffectiveDate.After(finalBarDate) {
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
			origAdj := b.AdjClose
			if origAdj.IsZero() {
				origAdj = b.RawClose
			}
			b.AdjClose = origAdj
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
		allNonHaltedOnGrid := dartActionsOK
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
			b.PrevClose = adjustPrevCloseForSplit(prevClose, splitOnDate[b.Date.Int()])
			if !b.IsHalted && !isBarOnKRXTickGrid(b.RawOpen, b.RawHigh, b.RawLow, b.RawClose, market, b.Date) {
				allNonHaltedOnGrid = false
			}
			outBars = append(outBars, b)
			if !b.RawClose.IsZero() {
				prevClose = b.RawClose
			}
		}
		for i := range outBars {
			outBars[i].VerifiedRaw = allNonHaltedOnGrid && !outBars[i].IsHalted
		}
	}

	var tLast timeline.Date
	for i := range outBars {
		b := outBars[i]
		if b.IsDelisted {
			continue
		}
		if delist.IsDelisted && !delist.DelistDate.IsZero() && b.Date.After(delist.DelistDate) {
			continue
		}
		if !b.IsHalted {
			tLast = b.Date
		}
	}

	var effectiveDelistDate timeline.Date
	if delist.IsDelisted {
		for i := range outBars {
			if tLast.IsZero() || outBars[i].Date.After(tLast) {
				outBars[i].IsDelisted = true
				outBars[i].VerifiedRaw = false
			}
		}
		if !tLast.IsZero() {
			if delist.DelistDate.After(tLast) {
				effectiveDelistDate = delist.DelistDate
			} else {
				effectiveDelistDate = instrument.AddKRXTradingDays(tLast, 1)
			}
		} else if !delist.DelistDate.IsZero() {
			effectiveDelistDate = delist.DelistDate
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
		openUs := ev.EffectiveDate.KSTMarketOpenMicros()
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
			corpRecords = append(corpRecords, StreamRecord{
				Kind:        "corp_action",
				Date:        ev.EffectiveDate,
				EventTs:     timeline.NewEventTs(openUs),
				AvailableTs: timeline.NewAvailableTs(openUs),
				ReceivedTs:  timeline.NewReceivedTs(openUs),
				Symbol:      symbol,
				Market:      marketStr,
				CorpAction: &StreamCorpAction{
					ActionKind:   "SPLIT",
					Num:          ev.Num,
					Den:          ev.Den,
					CashPerShare: cilPx,
				},
			})
		case opendart.ActionRightsIssue:
			if ev.Num <= 0 || ev.Den <= 0 {
				return nil, nil, fmt.Errorf("reconcile %s: invalid rights ratio %d/%d on %s", symbol, ev.Num, ev.Den, ev.EffectiveDate.ISO())
			}
			corpRecords = append(corpRecords, StreamRecord{
				Kind:        "corp_action",
				Date:        ev.EffectiveDate,
				EventTs:     timeline.NewEventTs(openUs),
				AvailableTs: timeline.NewAvailableTs(openUs),
				ReceivedTs:  timeline.NewReceivedTs(openUs),
				Symbol:      symbol,
				Market:      marketStr,
				CorpAction: &StreamCorpAction{
					ActionKind:        "RIGHTS_ENTITLEMENT",
					Num:               ev.Num,
					Den:               ev.Den,
					CashPerShare:      ev.CashPerShare,
					EntitlementSymbol: symbol + ".RT",
				},
			})
		}
	}

	if delist.IsDelisted && !effectiveDelistDate.IsZero() {
		openUs := effectiveDelistDate.KSTMarketOpenMicros()
		corpRecords = append(corpRecords, StreamRecord{
			Kind:        "corp_action",
			Date:        effectiveDelistDate,
			EventTs:     timeline.NewEventTs(openUs),
			AvailableTs: timeline.NewAvailableTs(openUs),
			ReceivedTs:  timeline.NewReceivedTs(openUs),
			Symbol:      symbol,
			Market:      marketStr,
			CorpAction: &StreamCorpAction{
				ActionKind:   "DELIST",
				CashPerShare: delist.CashPerShare,
			},
		})
	}

	return outBars, corpRecords, nil
}
