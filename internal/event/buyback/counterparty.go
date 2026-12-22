package buyback

import (
	"regexp"
	"slices"
	"strings"

	"parangsae/internal/event"
)

type counterparty struct {
	name     string
	relation string
}

var (
	reCounterpartyHeading = regexp.MustCompile(`처\s*분\s*대\s*상\s*자\s*별[^\n]*\n`)
	reCounterpartyNote    = regexp.MustCompile(`^(?:※|[(\[]?\s*(?:\*\s*[0-9]*|주\s*[0-9]+)\s*[)\]])`)
	reCounterpartyTotal   = regexp.MustCompile(`^(?:-|[합총소]?계)?$`)
	reEmployeeName        = regexp.MustCompile(`(?:^|당사|등기)임원|(?:^|[^교])직원|종업원|근로자|퇴직자|우리사주|복지기금`)
	reEmployeeRelation    = regexp.MustCompile(`(?:임원|직원|이사|감사)(?:\([^)]*\))?$`)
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

func disposalCounterparties(body string) []counterparty {
	heading := reCounterpartyHeading.FindStringIndex(body)
	if heading == nil {
		return nil
	}
	section, _, _ := strings.Cut(body[heading[1]:], "【")
	var parties []counterparty
	for _, row := range counterpartyRows(section) {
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
