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
	reAuditAnchor      = regexp.MustCompile(`감\s*사\s*의\s*견`)
)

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
	var dps int64
	if tail := event.AnchorTail(plainText, reDPSAnchor, 64); tail != "" {
		if v, ok := event.ParseWonKRW(tail, "원"); ok && v >= 0 {
			dps = v
		}
	}
	compact := event.StripInlineSpaces(plainText)
	hasCum := kind == EventAGM && strings.Contains(compact, "집중투표")
	hasProp := kind == EventAGM && strings.Contains(compact, "주주제안")
	opinion := ""
	if kind == EventAudit {
		tail := event.AnchorTail(plainText, reAuditAnchor, 48)
		ct := event.StripInlineSpaces(tail)
		switch {
		case strings.Contains(ct, "의견거절"):
			opinion = "disclaimer"
		case strings.Contains(ct, "부적정"):
			opinion = "adverse"
		case strings.Contains(ct, "한정"):
			opinion = "qualified"
		case strings.Contains(ct, "적정"):
			opinion = "unqualified"
		}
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
