package rights

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func parseRatioCell(raw string) fixed.Int128 {
	cleaned := strings.TrimSpace(reFootnoteTag.ReplaceAllString(raw, " "))
	cleaned = strings.TrimSpace(strings.TrimSuffix(cleaned, "주"))
	if cleaned == "" || cleaned == "-" {
		return fixed.Int128{}
	}
	if dot := strings.IndexByte(cleaned, '.'); dot >= 4 {
		return fixed.Int128{}
	}
	val, err := fixed.ParseInt128(truncateDecimal12(cleaned))
	if err != nil || val.Sign() <= 0 {
		return fixed.Int128{}
	}
	return val
}

func extractAllotRatio(txt string, allowPreferredFallback bool) fixed.Int128 {
	for _, loc := range reAllotRatioAnchor.FindAllStringIndex(txt, -1) {
		win := sliceRunes(txt[loc[1]:], 240)
		if stop := reAllotRatioStop.FindStringIndex(win); stop != nil {
			win = win[:stop[0]]
		}
		if ratio := extractAllotFromWindow(win, allowPreferredFallback); ratio.Sign() > 0 {
			return ratio
		}
	}
	return fixed.Int128{}
}

func extractAllotFromWindow(win string, allowPreferredFallback bool) fixed.Int128 {
	winLines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(win, "\r\n", "\n"), "\r", "\n"), "\n")
	for i := 0; i+1 < len(winLines); i++ {
		hdr := strings.TrimSpace(winLines[i])
		if hdr == "" {
			continue
		}
		if ratio := extractAllotPipe(winLines[i+1:], hdr, allowPreferredFallback); ratio.Sign() > 0 {
			return ratio
		}
		if ratio := extractAllotWS(winLines[i+1:], hdr, allowPreferredFallback); ratio.Sign() > 0 {
			return ratio
		}
	}
	if allowPreferredFallback {
		if ratio := matchAllotRow(win, reAllotRowOther); ratio.Sign() > 0 {
			return ratio
		}
	}
	if ratio := matchAllotRow(win, reAllotRowCommon); ratio.Sign() > 0 {
		return ratio
	}
	return matchAllotRow(win, reAllotInline)
}

func extractAllotPipe(afterLines []string, hdr string, allowPreferredFallback bool) fixed.Int128 {
	if !strings.Contains(hdr, "|") || (!reCommonClass.MatchString(hdr) && !reOtherClass.MatchString(hdr)) {
		return fixed.Int128{}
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
		if ratio := pickRatioFromCells(cells, comCol, othCol, allowPreferredFallback); ratio.Sign() > 0 {
			return ratio
		}
	}
	return fixed.Int128{}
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

func pickRatioFromCells(cells []string, comCol, othCol int, allowPreferredFallback bool) fixed.Int128 {
	var comRatio, othRatio fixed.Int128
	if comCol >= 0 && comCol < len(cells) {
		comRatio = parseRatioCell(cells[comCol])
	}
	if othCol >= 0 && othCol < len(cells) {
		othRatio = parseRatioCell(cells[othCol])
	}
	return selectRatio(comRatio, othRatio, allowPreferredFallback)
}

func extractAllotWS(afterLines []string, hdr string, allowPreferredFallback bool) fixed.Int128 {
	if strings.Contains(hdr, "|") {
		return fixed.Int128{}
	}
	lc := reCommonClass.FindStringIndex(hdr)
	lo := reOtherClass.FindStringIndex(hdr)
	if lc == nil || lo == nil {
		return fixed.Int128{}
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
			return fixed.Int128{}
		}
		cRaw, oRaw := matches[0][1], matches[1][1]
		if !commonFirst {
			cRaw, oRaw = matches[1][1], matches[0][1]
		}
		return selectRatio(parseRatioCell(cRaw), parseRatioCell(oRaw), allowPreferredFallback)
	}
	return fixed.Int128{}
}

func selectRatio(comRatio, othRatio fixed.Int128, allowPreferredFallback bool) fixed.Int128 {
	if allowPreferredFallback && othRatio.Sign() > 0 {
		return othRatio
	}
	if comRatio.Sign() > 0 {
		return comRatio
	}
	return fixed.Int128{}
}

func matchAllotRow(win string, re *event.Pattern) fixed.Int128 {
	m := re.FindStringSubmatch(win)
	if len(m) != 2 {
		return fixed.Int128{}
	}
	return parseRatioCell(m[1])
}
