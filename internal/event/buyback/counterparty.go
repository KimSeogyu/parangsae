package buyback

import (
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
)

type counterparty struct {
	name     string
	relation string
}

var (
	reCounterpartyHeading = event.LazyPattern(`처\s*분\s*대\s*상\s*자\s*별[^\n]*\n`)
	reCounterpartyNote    = event.LazyPattern(`^(?:※|[(\[]?\s*(?:\*\s*[0-9]*|주\s*[0-9]+)\s*[)\]])`)
	reCounterpartyTotal   = event.LazyPattern(`^(?:-|[합총소]?계)?$`)
	reEmployeeName        = event.LazyPattern(`(?:^|당사|등기)임원|(?:^|[^교])직원|종업원|(?:^|당사)근로자|퇴직자|우리사주|복지기금`)
	reEmployeeRelation    = event.LazyPattern(`^(?:(?:당사|회사|계열회사|계열사|자회사|종속회사)의?)?(?:미?등기|사내|사외|대표|비?상근)?(?:임원|직원|임직원|이사|감사)(?:\([^)]*\))?$`)
)

func (c counterparty) isOutsider() bool {
	return !reEmployeeName.MatchString(c.name) && !reEmployeeRelation.MatchString(c.relation)
}

func counterpartyRows(section string) [][]string {
	lines := strings.Split(section, "\n")
	header := slices.IndexFunc(lines, func(line string) bool {
		return strings.HasPrefix(event.StripInlineSpaces(line), "처분대상자")
	})
	if header < 0 {
		return nil
	}
	lines = lines[header:]
	if strings.Contains(lines[0], "|") {
		rows := make([][]string, 0, len(lines))
		for _, line := range lines[1:] {
			rows = append(rows, strings.Split(line, "|"))
		}
		return rows
	}
	width := 1 + slices.IndexFunc(lines, func(line string) bool { return event.StripInlineSpaces(line) == "비고" })
	if width == 0 {
		return nil
	}
	return slices.Collect(slices.Chunk(lines[width:], width))
}

func namedCounterparties(rows [][]string) []counterparty {
	var parties []counterparty
	for _, row := range rows {
		name := event.StripInlineSpaces(row[0])
		if reCounterpartyNote.MatchString(name) {
			break
		}
		if len(row) > 1 && !reCounterpartyTotal.MatchString(name) {
			parties = append(parties, counterparty{name: name, relation: event.StripInlineSpaces(row[1])})
		}
	}
	return parties
}

func disposalCounterparties(body string) []counterparty {
	for _, heading := range reCounterpartyHeading.FindAllStringIndex(body, -1) {
		section, _, _ := strings.Cut(body[heading[1]:], "【")
		if parties := namedCounterparties(counterpartyRows(section)); len(parties) > 0 {
			return parties
		}
	}
	return nil
}
