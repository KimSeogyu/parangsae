package mezzanine

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

var (
	prevPriceLabel    = event.NewFormLabel("조정전 전환가액", "조정전 행사가액", "조정전 교환가액")
	refixedPriceLabel = event.NewFormLabel("조정후 전환가액", "조정후 행사가액", "조정후 교환가액")

	reConvPriceAnchor = event.LazyPattern(`(?:전\s*환|행\s*사|교\s*환)\s*가\s*액`)
	reFloorBpsAnchor  = event.LazyPattern(`(?:최\s*저\s*조\s*정\s*가\s*액\s*비\s*율|리\s*픽\s*싱\s*하\s*한|하\s*한\s*비\s*율)`)
	reBeforeHeader    = event.LazyPattern(`조\s*정\s*전`)
	reAfterHeader     = event.LazyPattern(`조\s*정\s*후`)
)

func splitPipeCells(line string) []string {
	t := strings.TrimSpace(line)
	if len(t) >= 2 && strings.HasPrefix(t, "|") && strings.HasSuffix(t, "|") {
		t = t[1 : len(t)-1]
	}
	raw := strings.Split(t, "|")
	out := make([]string, len(raw))
	for i, c := range raw {
		out[i] = strings.TrimSpace(c)
	}
	return out
}

func isPipeSeparator(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" || !strings.Contains(t, "-") {
		return false
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		if c != '-' && c != '|' && c != ':' && c != ' ' && c != '\t' {
			return false
		}
	}
	return true
}

func findRefixCols(cells []string) (int, int) {
	beforeCol, afterCol := -1, -1
	for idx, c := range cells {
		if beforeCol < 0 && reBeforeHeader.MatchString(c) && !reAfterHeader.MatchString(c) {
			beforeCol = idx
		}
		if afterCol < 0 && reAfterHeader.MatchString(c) {
			afterCol = idx
		}
	}
	return beforeCol, afterCol
}

func isRefixPriceRow(row []string, beforeCol, afterCol int) bool {
	for ci := range row {
		if ci == beforeCol || ci == afterCol {
			continue
		}
		if reConvPriceAnchor.MatchString(row[ci]) {
			return true
		}
	}
	return false
}

func scanRefixTableRows(lines []string, startIdx, beforeCol, afterCol int) (int64, int64, bool) {
	for j := startIdx + 1; j < len(lines); j++ {
		trimmed := strings.TrimSpace(lines[j])
		if trimmed == "" || isPipeSeparator(trimmed) {
			continue
		}
		if !strings.Contains(trimmed, "|") {
			return 0, 0, false
		}
		row := splitPipeCells(trimmed)
		if len(row) <= beforeCol || len(row) <= afterCol || !isRefixPriceRow(row, beforeCol, afterCol) {
			continue
		}
		pBefore, okB := event.ParseWonKRW(row[beforeCol], "원")
		pAfter, okA := event.ParseWonKRW(row[afterCol], "원")
		if okB && okA && pBefore > 0 && pAfter > 0 {
			return pBefore, pAfter, true
		}
	}
	return 0, 0, false
}

func extractRefixTablePrices(plainText string) (int64, int64, bool) {
	lines := strings.Split(strings.ReplaceAll(plainText, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if !strings.Contains(line, "|") {
			continue
		}
		beforeCol, afterCol := findRefixCols(splitPipeCells(line))
		if beforeCol < 0 || afterCol < 0 {
			continue
		}
		if pBefore, pAfter, ok := scanRefixTableRows(lines, i, beforeCol, afterCol); ok {
			return pBefore, pAfter, true
		}
	}
	return 0, 0, false
}

func readRefixPrices(form string) (event.FormNumber, event.FormNumber) {
	prev, after := prevPriceLabel.ReadWon(form), refixedPriceLabel.ReadWon(form)
	if prev.Read && after.Read {
		return prev, after
	}
	tablePrev, tableAfter, ok := extractRefixTablePrices(form)
	if !ok {
		return prev, after
	}
	if !prev.Read {
		prev = event.FormNumber{Value: tablePrev, Read: true}
	}
	if !after.Read {
		after = event.FormNumber{Value: tableAfter, Read: true}
	}
	return prev, after
}

func extractFloorBps(form string) fixed.Bps {
	tail := event.AnchorTail(form, reFloorBpsAnchor, 64)
	if tail == "" {
		return fixed.Bps{}
	}
	if sb, ok := event.ParsePctBps(tail); ok && sb.Int64() > 0 {
		if b, err := fixed.NewBps(sb.Int64()); err == nil {
			return b
		}
	}
	return fixed.Bps{}
}
