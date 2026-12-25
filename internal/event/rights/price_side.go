package rights

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func isSideBySidePriceHeaderLine(line string) bool {
	lc := reConfirmedPriceHeader.FindStringIndex(line)
	if lc == nil {
		return false
	}
	lp := rePlannedPriceHeader.FindStringIndex(line)
	if lp == nil {
		return false
	}
	midStart, midEnd := lc[1], lp[0]
	if lp[0] < lc[0] {
		midStart, midEnd = lp[1], lc[0]
	}
	if midEnd < midStart {
		return false
	}
	between := reFootnoteTag.ReplaceAllString(line[midStart:midEnd], " ")
	for i := 0; i < len(between); i++ {
		if between[i] >= '0' && between[i] <= '9' {
			return false
		}
	}
	return true
}

func wsPriceColumnRanks(hdr string, confLoc, planLoc []int) [2]int {
	targets := [2][]int{confLoc, planLoc}
	var ranks [2]int
	skipped := reWsSkippedPriceColHdr.FindAllStringIndex(hdr, -1)
	for i, t := range targets {
		for _, sk := range skipped {
			if sk[0] < t[0] {
				ranks[i]++
			}
		}
		if targets[1-i][0] < t[0] {
			ranks[i]++
		}
	}
	return ranks
}

func extractSideBySideIssuePrice(txt string, allowPreferredFallback bool) (fixed.Int128, fixed.Int128) {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(txt, "\r\n", "\n"), "\r", "\n"), "\n")
	for i := 0; i+1 < len(lines); i++ {
		hdr := strings.TrimSpace(lines[i])
		if !isSideBySidePriceHeaderLine(hdr) {
			continue
		}
		var confPx, planPx fixed.Int128
		if strings.Contains(hdr, "|") {
			confPx, planPx = extractSideBySidePipe(lines[i+1:], hdr, allowPreferredFallback)
		} else {
			confPx, planPx = extractSideBySideWS(lines[i+1:], hdr, allowPreferredFallback)
		}
		if !confPx.IsZero() || !planPx.IsZero() {
			return confPx, planPx
		}
	}
	return fixed.Int128{}, fixed.Int128{}
}

func extractSideBySidePipe(afterLines []string, hdr string, allowPreferredFallback bool) (fixed.Int128, fixed.Int128) {
	confCol, planCol := findConfPlanPipeCols(splitRightsPipeRow(hdr))
	if confCol < 0 || planCol < 0 {
		return fixed.Int128{}, fixed.Int128{}
	}
	commonCells, otherCells, fallbackCells := pickPipePriceRows(afterLines)
	readRow := func(cells []string) (fixed.Int128, fixed.Int128) {
		if cells == nil {
			return fixed.Int128{}, fixed.Int128{}
		}
		var cPx, pPx fixed.Int128
		if confCol < len(cells) {
			cPx = parseRightsPriceCell(cells[confCol])
		}
		if planCol < len(cells) {
			pPx = parseRightsPriceCell(cells[planCol])
		}
		return cPx, pPx
	}
	return pickConfPlanPair(commonCells != nil, otherCells != nil, allowPreferredFallback, func(kind int) (fixed.Int128, fixed.Int128) {
		switch kind {
		case 0:
			return readRow(otherCells)
		case 1:
			return readRow(commonCells)
		default:
			return readRow(fallbackCells)
		}
	})
}

func findConfPlanPipeCols(hdrCells []string) (int, int) {
	confCol, planCol := -1, -1
	for idx, c := range hdrCells {
		if confCol < 0 && reConfirmedPriceHeader.MatchString(c) {
			confCol = idx
		} else if planCol < 0 && rePlannedPriceHeader.MatchString(c) {
			planCol = idx
		}
	}
	return confCol, planCol
}

func pickPipePriceRows(afterLines []string) ([]string, []string, []string) {
	var commonCells, otherCells, fallbackCells []string
	limit := min(len(afterLines), 6)
	for j := 0; j < limit; j++ {
		rowStr := strings.TrimSpace(afterLines[j])
		if rowStr == "" || isRightsPipeSeparatorRow(rowStr) {
			continue
		}
		if !strings.Contains(rowStr, "|") {
			break
		}
		cells := splitRightsPipeRow(rowStr)
		assignPipeClassRow(cells, &commonCells, &otherCells, &fallbackCells)
	}
	return commonCells, otherCells, fallbackCells
}

func assignPipeClassRow(cells []string, commonCells, otherCells, fallbackCells *[]string) {
	isCom := reCommonClass.MatchString(cells[0])
	isOth := reOtherClass.MatchString(cells[0])
	switch {
	case isCom && *commonCells == nil:
		*commonCells = cells
	case isOth && *otherCells == nil:
		*otherCells = cells
	case !isCom && !isOth && *fallbackCells == nil:
		*fallbackCells = cells
	}
}

func extractSideBySideWS(afterLines []string, hdr string, allowPreferredFallback bool) (fixed.Int128, fixed.Int128) {
	lc := reConfirmedPriceHeader.FindStringIndex(hdr)
	lp := rePlannedPriceHeader.FindStringIndex(hdr)
	commonLine, otherLine, fallbackLine := pickWSPriceLines(afterLines)
	ranks := wsPriceColumnRanks(hdr, lc, lp)
	parseLine := func(line string) (fixed.Int128, fixed.Int128) {
		if line == "" {
			return fixed.Int128{}, fixed.Int128{}
		}
		stripped := reFootnoteTag.ReplaceAllString(reLeadingPriceClass.ReplaceAllString(line, ""), " ")
		toks := rePriceCellTok.FindAllString(stripped, -1)
		if len(toks) < 2 || ranks[0] >= len(toks) || ranks[1] >= len(toks) {
			return fixed.Int128{}, fixed.Int128{}
		}
		return parseRightsPriceCell(toks[ranks[0]]), parseRightsPriceCell(toks[ranks[1]])
	}
	return pickConfPlanPair(commonLine != "", otherLine != "", allowPreferredFallback, func(kind int) (fixed.Int128, fixed.Int128) {
		switch kind {
		case 0:
			return parseLine(otherLine)
		case 1:
			return parseLine(commonLine)
		default:
			return parseLine(fallbackLine)
		}
	})
}

func pickWSPriceLines(afterLines []string) (string, string, string) {
	var commonLine, otherLine, fallbackLine string
	limit := min(len(afterLines), 6)
	for j := 0; j < limit; j++ {
		rowStr := strings.TrimSpace(afterLines[j])
		if rowStr == "" {
			if commonLine != "" || otherLine != "" || fallbackLine != "" {
				break
			}
			continue
		}
		if reRecordDateAnchor.MatchString(rowStr) || reAllotRatioAnchor.MatchString(rowStr) {
			break
		}
		assignWSClassLine(rowStr, &commonLine, &otherLine, &fallbackLine)
	}
	return commonLine, otherLine, fallbackLine
}

func assignWSClassLine(rowStr string, commonLine, otherLine, fallbackLine *string) {
	isCom := reCommonClass.MatchString(rowStr)
	isOth := reOtherClass.MatchString(rowStr)
	switch {
	case isCom && *commonLine == "":
		*commonLine = rowStr
	case isOth && *otherLine == "":
		*otherLine = rowStr
	case !isCom && !isOth && *fallbackLine == "":
		*fallbackLine = rowStr
	}
}

func pickConfPlanPair(hasCom, hasOth, allowPref bool, read func(int) (fixed.Int128, fixed.Int128)) (fixed.Int128, fixed.Int128) {
	var confPx, planPx fixed.Int128
	if allowPref && hasOth {
		confPx, planPx = read(0)
	}
	if confPx.IsZero() && planPx.IsZero() && hasCom {
		confPx, planPx = read(1)
	}
	if confPx.IsZero() && planPx.IsZero() {
		confPx, planPx = read(2)
	}
	return confPx, planPx
}
