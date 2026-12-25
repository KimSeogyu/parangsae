package governance

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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

func (Doc) DisclosureFamily() event.Family { return event.FamilyGovernance }

type Parser struct{}

var (
	reRecordDateAnchor = event.LazyPattern(`(?:배\s*당\s*기\s*준\s*일|기\s*준\s*일)`)
	reDPSAnchor        = event.LazyPattern(`(?:1\s*주\s*당\s*배\s*당\s*금|주\s*당\s*배\s*당\s*금|현\s*금\s*배\s*당\s*금)`)
	reDPSStop          = event.LazyPattern(`(?:배\s*당\s*기\s*준\s*일|시\s*가\s*배\s*당|배\s*당\s*금\s*총\s*액|이\s*사\s*회\s*결\s*의\s*일)`)
	reCommonLabel      = event.LazyPattern(`보\s*통\s*주(?:식)?`)
	rePreferredLabel   = event.LazyPattern(`(?:우\s*선\s*주(?:식)?|종\s*류\s*주(?:식)?)`)
	reAuditAnchor      = event.LazyPattern(`감\s*사\s*의\s*견`)
	reParenBlock       = event.LazyPattern(`\([^)]*\)`)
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
	return ok && !event.IsAttachmentOnlyAmendment(reportName)
}

func (Parser) Parse(in event.DisclosureInput) (event.ParsedDisclosure, error) {
	kind, ok := classifyEventKind(in.ReportName)
	if !ok {
		return event.ParsedDisclosure{}, fmt.Errorf("governance: unsupported report_name %q", in.ReportName)
	}
	dt, err := timeline.ParseDate(in.RceptDt)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	var recDate timeline.Date
	if tail := event.AnchorTail(in.PlainText, reRecordDateAnchor, 64); tail != "" {
		recDate = event.ParseFirstDate(tail)
	}
	dps := extractDPSForStock(in.PlainText, in.StockCode)
	compact := event.StripInlineSpaces(in.PlainText)
	hasCum := kind == EventAGM && strings.Contains(compact, "집중투표")
	hasProp := kind == EventAGM && strings.Contains(compact, "주주제안")
	opinion := ""
	if kind == EventAudit {
		opinion = extractAuditOpinion(in.PlainText)
	}
	isAmend := event.IsAmendmentTitle(in.ReportName)
	supersedes := ""
	if isAmend {
		supersedes = event.ExtractParentRceptNo(in.PlainText, in.RceptNo)
	}
	doc := Doc{
		RceptNo:                in.RceptNo,
		RceptDate:              dt,
		StockCode:              in.StockCode,
		CorpName:               in.CorpName,
		ReportName:             in.ReportName,
		Kind:                   kind,
		RecordDate:             recDate,
		DPS:                    dps,
		HasCumulativeVoting:    hasCum,
		HasShareholderProposal: hasProp,
		AuditOpinion:           opinion,
		IsAmendment:            isAmend,
	}
	return event.ParsedDisclosure{
		Family:     event.FamilyGovernance,
		RceptNo:    in.RceptNo,
		Supersedes: supersedes,
		StockCode:  in.StockCode,
		ReportName: in.ReportName,
		EventDate:  dt,
		Detail:     doc,
	}, nil
}
