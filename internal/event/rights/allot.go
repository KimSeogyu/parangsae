package rights

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func parseRatioCellTicks(raw string) int64 {
	cleaned := strings.TrimSpace(reFootnoteTag.ReplaceAllString(raw, " "))
	cleaned = strings.TrimSpace(strings.TrimSuffix(cleaned, "주"))
	if cleaned == "" || cleaned == "-" {
		return 0
	}
	if dot := strings.IndexByte(cleaned, '.'); dot >= 4 {
		return 0
	}
	ticks, err := fixed.ParseDecimal(truncateDecimal8(cleaned))
	if err != nil || ticks <= 0 {
		return 0
	}
	return ticks
}

func extractAllotRatioTicks(txt string, allowPreferredFallback bool) int64 {
	for _, loc := range reAllotRatioAnchor.FindAllStringIndex(txt, -1) {
		win := sliceRunes(txt[loc[1]:], 240)
		if stop := reAllotRatioStop.FindStringIndex(win); stop != nil {
			win = win[:stop[0]]
		}
		if ticks := extractAllotFromWindow(win, allowPreferredFallback); ticks > 0 {
			return ticks
		}
	}
	return 0
}

func extractAllotFromWindow(win string, allowPreferredFallback bool) int64 {
	winLines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(win, "\r\n", "\n"), "\r", "\n"), "\n")
	for i := 0; i+1 < len(winLines); i++ {
		hdr := strings.TrimSpace(winLines[i])
		if hdr == "" {
			continue
		}
		if ticks := extractAllotPipe(winLines[i+1:], hdr, allowPreferredFallback); ticks > 0 {
			return ticks
		}
		if ticks := extractAllotWS(winLines[i+1:], hdr, allowPreferredFallback); ticks > 0 {
			return ticks
		}
	}
	if allowPreferredFallback {
		if ticks := matchAllotRow(win, reAllotRowOther); ticks > 0 {
			return ticks
		}
	}
	if ticks := matchAllotRow(win, reAllotRowCommon); ticks > 0 {
		return ticks
	}
	return matchAllotRow(win, reAllotInline)
}

func extractAllotPipe(afterLines []string, hdr string, allowPreferredFallback bool) int64 {
	if !strings.Contains(hdr, "|") || (!reCommonClass.MatchString(hdr) && !reOtherClass.MatchString(hdr)) {
		return 0
	}
	comCol, othCol := findClassPipeCols(splitRightsPipeRow(hdr))
	limit := min(len(afterLines), 4)
	for j := 0; j < limit; j++ {
		rowStr := strings.TrimSpace(afterLines[j])
		if rowStr == "" || isRightsPipeSeparatorRow(rowStr) {
			continue
		}
		if !strings.Contains(rowStr, "|") {
			break
		}
		cells := splitRightsPipeRow(rowStr)
		if ticks := pickRatioFromCells(cells, comCol, othCol, allowPreferredFallback); ticks > 0 {
			return ticks
		}
	}
	return 0
}

func findClassPipeCols(hdrCells []string) (int, int) {
	comCol, othCol := -1, -1
	for idx, c := range hdrCells {
		if comCol < 0 && reCommonClass.MatchString(c) {
			comCol = idx
		} else if othCol < 0 && reOtherClass.MatchString(c) {
			othCol = idx
		}
	}
	return comCol, othCol
}

func pickRatioFromCells(cells []string, comCol, othCol int, allowPreferredFallback bool) int64 {
	var comTicks, othTicks int64
	if comCol >= 0 && comCol < len(cells) {
		comTicks = parseRatioCellTicks(cells[comCol])
	}
	if othCol >= 0 && othCol < len(cells) {
		othTicks = parseRatioCellTicks(cells[othCol])
	}
	return selectRatioTicks(comTicks, othTicks, allowPreferredFallback)
}

func extractAllotWS(afterLines []string, hdr string, allowPreferredFallback bool) int64 {
	if strings.Contains(hdr, "|") {
		return 0
	}
	lc := reCommonClass.FindStringIndex(hdr)
	lo := reOtherClass.FindStringIndex(hdr)
	if lc == nil || lo == nil {
		return 0
	}
	commonFirst := lc[0] < lo[0]
	limit := min(len(afterLines), 3)
	for j := 0; j < limit; j++ {
		rowStr := strings.TrimSpace(afterLines[j])
		if rowStr == "" {
			continue
		}
		stripped := reFootnoteTag.ReplaceAllString(reAllotRowLabelStrip.ReplaceAllString(rowStr, ""), " ")
		matches := reAllotCellTok.FindAllStringSubmatch(stripped, -1)
		if len(matches) < 2 {
			return 0
		}
		cRaw, oRaw := matches[0][1], matches[1][1]
		if !commonFirst {
			cRaw, oRaw = matches[1][1], matches[0][1]
		}
		return selectRatioTicks(parseRatioCellTicks(cRaw), parseRatioCellTicks(oRaw), allowPreferredFallback)
	}
	return 0
}

func selectRatioTicks(comTicks, othTicks int64, allowPreferredFallback bool) int64 {
	if allowPreferredFallback && othTicks > 0 {
		return othTicks
	}
	if comTicks > 0 {
		return comTicks
	}
	return 0
}

func matchAllotRow(win string, re *event.Pattern) int64 {
	m := re.FindStringSubmatch(win)
	if len(m) != 2 {
		return 0
	}
	return parseRatioCellTicks(m[1])
}
