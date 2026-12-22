package tender

import "strings"

func splitTenderAmendmentSections(reportName, plainText string) (string, string) {
	if !isTenderAmendment(reportName) {
		return plainText, ""
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(plainText, "\r\n", "\n"), "\r", "\n")
	if titles := reRestatedFilingTitle.FindAllStringIndex(norm, -1); len(titles) > 0 {
		at := titles[len(titles)-1][0]
		return norm[at:], projectAmendedPreamble(joinMarkerCells(isolateBlockMarkers(norm[:at])))
	}
	main, fallback := splitUnrestatedAmendment(isolateBlockMarkers(norm))
	return dropPreAmendmentValues(joinMarkerCells(main)), fallback
}

func isolateBlockMarkers(text string) string {
	return reNumberedBlockMarker.ReplaceAllString(reGluedBlockMarker.ReplaceAllString(text, "정정 ${1}\n${2}"), "${1}\n정정 ${2}")
}

const verticalTableHeader = "정정 전 정정 후"

func joinMarkerCells(text string) string {
	return reAdjacentMarkerCells.ReplaceAllString(text, verticalTableHeader)
}

func splitUnrestatedAmendment(norm string) (string, string) {
	lines := strings.Split(norm, "\n")
	hdrIdx := findAmendHeaderIdx(lines[:min(len(lines), 80)])
	if hdrIdx < 0 {
		return norm, ""
	}
	hdr, ok := parseAmendHeader(hdrIdx, lines[hdrIdx])
	if !ok {
		return norm, ""
	}
	return splitSideBySideAmend(lines, hdr)
}

func dropPreAmendmentValues(text string) string {
	p := preambleProjector{}
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == verticalTableHeader:
			p.inTable = true
		case p.stepBlockMarker(trimmed):
		case p.inTable && (reStandaloneDocTitle.MatchString(trimmed) || reBracketSectionHdr.MatchString(trimmed)):
			p.inTable = false
		case !p.inTable && !p.inBefore:
			p.kept = append(p.kept, line)
		}
	}
	return strings.Join(p.kept, "\n")
}

func projectAmendedPreamble(preamble string) string {
	p := preambleProjector{}
	for line := range strings.SplitSeq(preamble, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			p.stepPreambleLine(line)
		}
	}
	return strings.Join(p.kept, "\n")
}

type preambleProjector struct {
	hdr      amendHeader
	inTable  bool
	inBefore bool
	kept     []string
}

func (p *preambleProjector) stepPreambleLine(line string) {
	if p.stepTableHeader(line) || p.stepBlockMarker(line) || p.inBefore {
		return
	}
	if !p.inTable {
		p.kept = append(p.kept, line)
		return
	}
	if cells := splitPipeRow(line); p.hdr.isPipe && p.hdr.afterCol < len(cells) {
		p.kept = append(p.kept, cells[0]+" : "+cells[p.hdr.afterCol])
	}
}

func (p *preambleProjector) stepTableHeader(line string) bool {
	if p.inTable || !reAmendBefore.MatchString(line) || !reAmendAfter.MatchString(line) {
		return false
	}
	hdr, ok := parseAmendHeader(0, line)
	p.hdr, p.inTable, p.inBefore = hdr, ok, !ok
	return true
}

func (p *preambleProjector) stepBlockMarker(line string) bool {
	if reAmendBefore.MatchString(line) && reAmendAfter.MatchString(line) {
		return false
	}
	if reAmendVertBefore.MatchString(line) {
		p.inTable, p.inBefore = false, true
		return true
	}
	marker := reAmendVertAfter.FindString(line)
	if marker == "" {
		return false
	}
	p.inTable, p.inBefore = false, false
	if rest := strings.TrimSpace(line[len(marker):]); rest != "" {
		p.kept = append(p.kept, rest)
	}
	return true
}
