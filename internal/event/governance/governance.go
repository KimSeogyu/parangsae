package governance

import (
	"fmt"
	"regexp"
	"strings"

	"parangsae/internal/event"
	"parangsae/internal/timeline"
)

type EventKind string

const (
	EventDividend EventKind = "dividend"
	EventAGM      EventKind = "agm"
	EventAudit    EventKind = "audit"
)

type Doc struct {
	RceptNo                string
	RceptDate              timeline.Date
	StockCode              string
	CorpName               string
	ReportName             string
	Kind                   EventKind
	RecordDate             timeline.Date
	DPS                    int64
	HasCumulativeVoting    bool
	HasShareholderProposal bool
	AuditOpinion           string
	IsAmendment            bool
}

type Parser struct{}

var (
	reRecordDateAnchor = regexp.MustCompile(`(?:배\s*당\s*기\s*준\s*일|기\s*준\s*일)`)
	reDPSAnchor        = regexp.MustCompile(`(?:1\s*주\s*당\s*배\s*당\s*금|주\s*당\s*배\s*당\s*금|현\s*금\s*배\s*당\s*금)`)
	reDPSStop          = regexp.MustCompile(`(?:배\s*당\s*기\s*준\s*일|시\s*가\s*배\s*당|배\s*당\s*금\s*총\s*액|이\s*사\s*회\s*결\s*의\s*일)`)
	reCommonLabel      = regexp.MustCompile(`보\s*통\s*주(?:식)?`)
	rePreferredLabel   = regexp.MustCompile(`(?:우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?)`)
	reAuditAnchor      = regexp.MustCompile(`감\s*사\s*의\s*견`)
	reParenBlock       = regexp.MustCompile(`\([^)]*\)`)
)

func isPreferredKRXCode(stockCode string) bool {
	s := strings.TrimSpace(stockCode)
	return len(s) == 6 && s[5] != '0'
}

func extractDPSForStock(plainText, stockCode string) int64 {
	loc := reDPSAnchor.FindStringIndex(plainText)
	if loc == nil {
		return 0
	}
	end := loc[1] + 200
	if end > len(plainText) {
		end = len(plainText)
	}
	section := plainText[loc[1]:end]
	if stop := reDPSStop.FindStringIndex(section); stop != nil {
		section = section[:stop[0]]
	}
	wantPref := isPreferredKRXCode(stockCode)
	commonLoc := reCommonLabel.FindStringIndex(section)
	prefLoc := rePreferredLabel.FindStringIndex(section)

	if commonLoc == nil && prefLoc == nil {
		if nl := strings.IndexByte(section, '\n'); nl >= 0 {
			first := section[:nl]
			if strings.Trim(first, " \t\r:|：-") != "" {
				section = first
			}
		}
		if v, ok := event.ParseWonKRW(section, "원"); ok && v >= 0 {
			return v
		}
		return 0
	}

	if strings.Contains(section, "|") {
		lines := strings.Split(section, "\n")
		for idx, line := range lines {
			if !strings.Contains(line, "|") {
				continue
			}
			trimmed := strings.TrimSpace(line)
			if len(trimmed) >= 2 && strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") {
				trimmed = trimmed[1 : len(trimmed)-1]
			}
			cells := strings.Split(trimmed, "|")
			commonCol, prefCol := -1, -1
			for ci, c := range cells {
				if commonCol < 0 && reCommonLabel.MatchString(c) {
					commonCol = ci
				}
				if prefCol < 0 && rePreferredLabel.MatchString(c) {
					prefCol = ci
				}
			}
			if commonCol >= 0 || prefCol >= 0 {
				targetCol := commonCol
				if wantPref {
					targetCol = prefCol
				}
				if targetCol >= 0 {
					for next := idx + 1; next < len(lines); next++ {
						if !strings.Contains(lines[next], "|") {
							break
						}
						rt := strings.TrimSpace(lines[next])
						if len(rt) >= 2 && strings.HasPrefix(rt, "|") && strings.HasSuffix(rt, "|") {
							rt = rt[1 : len(rt)-1]
						}
						rc := strings.Split(rt, "|")
						if targetCol < len(rc) {
							if v, ok := event.ParseWonKRW(rc[targetCol], "원"); ok && v >= 0 {
								return v
							}
						}
					}
				}
			}
		}
	}

	var targetLoc, otherLoc []int
	if wantPref {
		targetLoc = prefLoc
		otherLoc = commonLoc
	} else {
		targetLoc = commonLoc
		otherLoc = prefLoc
	}
	if targetLoc == nil {
		return 0
	}
	sub := section[targetLoc[1]:]
	if otherLoc != nil && otherLoc[0] > targetLoc[1] {
		sub = section[targetLoc[1]:otherLoc[0]]
	}
	stop := -1
	for i := 0; i < len(sub); i++ {
		c := sub[i]
		if c == '/' || c == '\n' || c == ';' {
			stop = i
			break
		}
		if c == ',' {
			prevDigit := i > 0 && sub[i-1] >= '0' && sub[i-1] <= '9'
			nextDigit := i+1 < len(sub) && sub[i+1] >= '0' && sub[i+1] <= '9'
			if !(prevDigit && nextDigit) {
				stop = i
				break
			}
		}
	}
	if stop >= 0 {
		first := sub[:stop]
		if strings.Trim(first, " \t\r:|：-") != "" {
			sub = first
		}
	}
	if v, ok := event.ParseWonKRW(sub, "원"); ok && v >= 0 {
		return v
	}
	return 0
}

func extractAuditOpinion(plainText string) string {
	tail := event.AnchorTail(plainText, reAuditAnchor, 128)
	if tail == "" {
		return ""
	}
	cleaned := reParenBlock.ReplaceAllStringFunc(tail, func(block string) string {
		c := event.StripInlineSpaces(block)
		for _, neg := range []string{"없음", "없습니다", "없다", "해당없", "해당사항없", "아니", "아님", "않"} {
			if strings.Contains(c, neg) {
				return " "
			}
		}
		return block
	})
	ct := event.StripInlineSpaces(cleaned)
	type opHit struct {
		pos     int
		opinion string
	}
	best := opHit{pos: -1}
	consider := func(kw, op string) {
		searchFrom := 0
		for searchFrom < len(ct) {
			rel := strings.Index(ct[searchFrom:], kw)
			if rel < 0 {
				return
			}
			pos := searchFrom + rel
			searchFrom = pos + len(kw)
			if kw == "적정" && pos >= len("부") && ct[pos-len("부"):pos] == "부" {
				continue
			}
			after := ct[searchFrom:]
			afterRunes := []rune(after)
			if len(afterRunes) > 12 {
				after = string(afterRunes[:12])
			}
			negated := false
			for _, neg := range []string{"없음", "없습니다", "없다", "해당없", "아니", "아님", "않"} {
				if strings.Contains(after, neg) {
					negated = true
					break
				}
			}
			if negated {
				continue
			}
			if best.pos < 0 || pos < best.pos {
				best = opHit{pos: pos, opinion: op}
			}
			return
		}
	}
	consider("의견거절", "disclaimer")
	consider("부적정", "adverse")
	consider("한정", "qualified")
	consider("적정", "unqualified")
	return best.opinion
}

func (Parser) Family() event.Family { return event.FamilyGovernance }

func classifyEventKind(reportName string) (EventKind, bool) {
	c := event.StripInlineSpaces(reportName)
	switch {
	case strings.Contains(c, "현금") && strings.Contains(c, "배당"):
		return EventDividend, true
	case strings.Contains(c, "배당결정") || strings.Contains(c, "배당기준일"):
		return EventDividend, true
	case strings.Contains(c, "주주총회소집") || strings.Contains(c, "의결권대리행사"):
		return EventAGM, true
	case strings.Contains(c, "감사보고서") || strings.Contains(c, "감사의견"):
		return EventAudit, true
	default:
		return "", false
	}
}

func (Parser) Matches(reportName string) bool {
	_, ok := classifyEventKind(reportName)
	return ok
}

func (Parser) Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error) {
	kind, ok := classifyEventKind(reportName)
	if !ok {
		return event.ParsedDisclosure{}, fmt.Errorf("governance: unsupported report_name %q", reportName)
	}
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	var recDate timeline.Date
	if tail := event.AnchorTail(plainText, reRecordDateAnchor, 64); tail != "" {
		recDate = event.ParseFirstDate(tail)
	}
	dps := extractDPSForStock(plainText, stockCode)
	compact := event.StripInlineSpaces(plainText)
	hasCum := kind == EventAGM && strings.Contains(compact, "집중투표")
	hasProp := kind == EventAGM && strings.Contains(compact, "주주제안")
	opinion := ""
	if kind == EventAudit {
		opinion = extractAuditOpinion(plainText)
	}
	isAmend := event.IsAmendmentTitle(reportName)
	supersedes := ""
	if isAmend {
		supersedes = event.ExtractParentRceptNo(plainText, rceptNo)
	}
	doc := Doc{
		RceptNo:                rceptNo,
		RceptDate:              dt,
		StockCode:              stockCode,
		CorpName:               corpName,
		ReportName:             reportName,
		Kind:                   kind,
		RecordDate:             recDate,
		DPS:                    dps,
		HasCumulativeVoting:    hasCum,
		HasShareholderProposal: hasProp,
		AuditOpinion:           opinion,
		IsAmendment:            isAmend,
	}
	return event.ParsedDisclosure{
		Family:      event.FamilyGovernance,
		RceptNo:     rceptNo,
		Supersedes:  supersedes,
		StockCode:   stockCode,
		ReportName:  reportName,
		EventDate:   dt,
		AvailableTs: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
		Detail:      doc,
	}, nil
}
