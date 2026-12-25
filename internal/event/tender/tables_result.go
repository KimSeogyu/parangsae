package tender

import (
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func extractMultiColResultQtys(txt string, wantPreferred bool) multiColResult {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(txt, "\r\n", "\n"), "\r", "\n"), "\n")
	for i := 0; i+1 < len(lines); i++ {
		hdr := strings.TrimSpace(lines[i])
		if hdr == "" {
			continue
		}
		var out multiColResult
		if strings.Contains(hdr, "|") {
			out = extractPipeResultQtys(lines[i+1:], hdr, wantPreferred)
		} else {
			out = extractWSResultQtys(lines[i+1:], hdr)
		}
		if out.ok {
			return out
		}
	}
	return extractVerticalResultQtys(lines, wantPreferred)
}

func extractPipeResultQtys(afterLines []string, hdr string, wantPreferred bool) multiColResult {
	cols, ok := findResultPipeCols(splitPipeRow(hdr))
	if !ok {
		return multiColResult{}
	}
	chosen := pickResultPipeRow(afterLines, cols, wantPreferred)
	if chosen == nil {
		return multiColResult{}
	}
	return readResultRowQtys(chosen, cols)
}

func findResultPipeCols(hdrCells []string) (resultPipeCols, bool) {
	if len(hdrCells) < 2 {
		return resultPipeCols{}, false
	}
	cols := resultPipeCols{classCol: -1, tCol: -1, eCol: -1, bCol: -1}
	for idx, c := range hdrCells {
		ct := strings.TrimSpace(c)
		if cols.classCol < 0 && reClassColHdr.MatchString(ct) {
			cols.classCol = idx
		}
		switch {
		case cols.tCol < 0 && reTargetQtyAnchor.MatchString(ct):
			cols.tCol = idx
			cols.matched++
		case cols.eCol < 0 && reTenderedQtyAnchor.MatchString(ct):
			cols.eCol = idx
			cols.matched++
		case cols.bCol < 0 && reBoughtQtyAnchor.MatchString(ct):
			cols.bCol = idx
			cols.matched++
		}
	}
	return cols, cols.matched >= 2
}

func pickResultPipeRow(afterLines []string, cols resultPipeCols, wantPreferred bool) []string {
	var rows classRows
	limit := min(len(afterLines), 8)
	for j := 0; j < limit; j++ {
		rowStr := strings.TrimSpace(afterLines[j])
		if rowStr == "" || isPipeSeparatorRow(rowStr) {
			continue
		}
		if !strings.Contains(rowStr, "|") {
			break
		}
		cells := splitPipeRow(rowStr)
		labelCell := cells[0]
		if cols.classCol >= 0 && cols.classCol < len(cells) {
			labelCell = cells[cols.classCol]
		}
		if reTotalRowLabel.MatchString(strings.TrimSpace(labelCell)) {
			if rows.fallback == nil {
				rows.fallback = cells
			}
			continue
		}
		assignResultPipeRow(labelCell, cells, &rows)
	}
	return selectClassSlice(rows, wantPreferred, false)
}

func assignResultPipeRow(labelCell string, cells []string, rows *classRows) {
	isCom := reCommonKeyword.MatchString(labelCell)
	isPrf := rePrefKeyword.MatchString(labelCell) || strings.Contains(labelCell, "기타주")
	switch {
	case isCom && rows.common == nil:
		rows.common = cells
	case isPrf && rows.pref == nil:
		rows.pref = cells
	case !isCom && !isPrf && rows.fallback == nil:
		rows.fallback = cells
	}
}

func readResultRowQtys(chosen []string, cols resultPipeCols) multiColResult {
	var out multiColResult
	if cols.tCol >= 0 && cols.tCol < len(chosen) {
		if q, ok := parseTargetQtyCell(chosen[cols.tCol]); ok {
			out.target, out.ok = q, true
		}
	}
	if cols.eCol >= 0 && cols.eCol < len(chosen) {
		if q, ok := parseQtyCell(chosen[cols.eCol]); ok {
			out.tendered, out.ok = q, true
		}
	}
	if cols.bCol >= 0 && cols.bCol < len(chosen) {
		if q, ok := parseQtyCell(chosen[cols.bCol]); ok {
			out.bought, out.ok = q, true
		}
	}
	return out
}

func extractWSResultQtys(afterLines []string, hdr string) multiColResult {
	lt := reTargetQtyAnchor.FindStringIndex(hdr)
	le := reTenderedQtyAnchor.FindStringIndex(hdr)
	maskedHdr := hdr
	if lt != nil {
		maskedHdr = hdr[:lt[0]] + strings.Repeat(" ", lt[1]-lt[0]) + hdr[lt[1]:]
	}
	lb := reBoughtQtyAnchor.FindStringIndex(maskedHdr)
	if lt == nil || le == nil || lb == nil {
		return multiColResult{}
	}
	dataIdx := 0
	for dataIdx < len(afterLines) && strings.TrimSpace(afterLines[dataIdx]) == "" {
		dataIdx++
	}
	if dataIdx >= len(afterLines) {
		return multiColResult{}
	}
	dataRow := reLeadingShareClassPrefix.ReplaceAllString(strings.TrimSpace(afterLines[dataIdx]), "")
	m := reResultThreeCells.FindStringSubmatch(dataRow)
	if len(m) != 4 {
		return multiColResult{}
	}
	cellsByRank := [3]fixed.Int128{}
	for k := 0; k < 3; k++ {
		if q, ok := parseQtyCell(m[k+1]); ok {
			cellsByRank[k] = q
		}
	}
	return multiColResult{
		target:   cellsByRank[rankOfThree(lt[0], le[0], lb[0])],
		tendered: cellsByRank[rankOfThree(le[0], lt[0], lb[0])],
		bought:   cellsByRank[rankOfThree(lb[0], lt[0], le[0])],
		ok:       true,
	}
}

func rankOfThree(target, other1, other2 int) int {
	rank := 0
	if target > other1 {
		rank++
	}
	if target > other2 {
		rank++
	}
	return rank
}
