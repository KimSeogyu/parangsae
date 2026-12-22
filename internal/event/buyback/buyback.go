package buyback

import (
	"fmt"
	"regexp"
	"strings"

	"parangsae/internal/event"
	"parangsae/internal/timeline"
)

type ActionKind string

const (
	ActionAcquire ActionKind = "acquire"
	ActionTrust   ActionKind = "trust"
	ActionDispose ActionKind = "dispose"
	ActionCancel  ActionKind = "cancel"
	ActionResult  ActionKind = "result"
)

type Doc struct {
	RceptNo          string
	RceptDate        timeline.Date
	StockCode        string
	CorpName         string
	ReportName       string
	Action           ActionKind
	Shares           int64
	AmountKRW        int64
	StartDate        timeline.Date
	EndDate          timeline.Date
	CancelDate       timeline.Date
	IsThirdPartyOrEB bool
	IsAmendment      bool
}

type Parser struct{}

var (
	reSharesAnchor = regexp.MustCompile(`(?:소\s*각\s*할\s*주\s*식\s*수?|취\s*득\s*예\s*정\s*주\s*식\s*수?|처\s*분\s*예\s*정\s*주\s*식\s*수?|취\s*득\s*주\s*식\s*수?|처\s*분\s*주\s*식\s*수?)`)
	reAmountAnchor = regexp.MustCompile(`(?:취\s*득\s*예\s*정\s*금\s*액|처\s*분\s*예\s*정\s*금\s*액|소\s*각\s*예\s*정\s*금\s*액|계\s*약\s*금\s*액|취\s*득\s*금\s*액|처\s*분\s*금\s*액)`)
	rePeriodAnchor = regexp.MustCompile(`(?:취\s*득\s*예\s*정\s*기\s*간|처\s*분\s*예\s*정\s*기\s*간|계\s*약\s*기\s*간|취\s*득\s*기\s*간|처\s*분\s*기\s*간)`)
	reCancelAnchor = regexp.MustCompile(`(?:소\s*각\s*예\s*정\s*일|소\s*각\s*일)`)
)

func anchorValueTail(text string, re *regexp.Regexp, maxBytes int) string {
	loc := re.FindStringIndex(text)
	if loc == nil {
		return ""
	}
	end := loc[1] + maxBytes
	if end > len(text) {
		end = len(text)
	}
	tail := text[loc[1]:end]
	lines := strings.Split(tail, "\n")
	for i, ln := range lines {
		if i > 3 {
			break
		}
		s := strings.TrimSpace(ln)
		if s == "" || s == "-" || s == ":" {
			continue
		}
		compact := event.StripInlineSpaces(s)
		switch compact {
		case "(주)", "(원)", "(천주)", "(만주)", "(천원)", "(백만원)", "(억원)", "보통주식", "보통주", "우선주식", "우선주", "기타주식", "합계", "총계":
			continue
		}
		return s
	}
	return event.AnchorTail(text, re, maxBytes)
}

func (Parser) Family() event.Family { return event.FamilyBuyback }

func classifyAction(reportName string) (ActionKind, bool) {
	compact := event.StripInlineSpaces(reportName)
	if !strings.Contains(compact, "자기주식") {
		return "", false
	}
	switch {
	case strings.Contains(compact, "결과보고서"):
		return ActionResult, true
	case strings.Contains(compact, "소각"):
		return ActionCancel, true
	case strings.Contains(compact, "처분"):
		return ActionDispose, true
	case strings.Contains(compact, "신탁"):
		return ActionTrust, true
	case strings.Contains(compact, "취득"):
		return ActionAcquire, true
	default:
		return "", false
	}
}

func (Parser) Matches(reportName string) bool {
	_, ok := classifyAction(reportName)
	return ok
}

func (Parser) Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error) {
	action, ok := classifyAction(reportName)
	if !ok {
		return event.ParsedDisclosure{}, fmt.Errorf("buyback: unsupported report_name %q", reportName)
	}
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	wonUnit := event.DetectTableWonUnit(plainText)
	shareUnit := event.DetectTableShareUnit(plainText)
	var shares, amount int64
	if tail := anchorValueTail(plainText, reSharesAnchor, 160); tail != "" {
		if v, ok := event.ParseShares(tail, shareUnit); ok && v > 0 {
			shares = v
		}
	}
	if tail := anchorValueTail(plainText, reAmountAnchor, 160); tail != "" {
		if v, ok := event.ParseWonKRW(tail, wonUnit); ok && v > 0 {
			amount = v
		}
	}
	var startD, endD, cancelD timeline.Date
	if tail := event.AnchorTail(plainText, rePeriodAnchor, 128); tail != "" {
		startD, endD = event.ParseDateRange(tail)
	}
	if tail := event.AnchorTail(plainText, reCancelAnchor, 96); tail != "" {
		cancelD = event.ParseFirstDate(tail)
	}
	isThirdOrEB := action == ActionDispose && event.HasUnnegatedKeyword(plainText, []string{
		"교환사채",
		"제3자",
		"시간외대량매매",
		"상호지분",
	})
	isAmend := event.IsAmendmentTitle(reportName)
	supersedes := ""
	if isAmend {
		supersedes = event.ExtractParentRceptNo(plainText, rceptNo)
	}
	doc := Doc{
		RceptNo:          rceptNo,
		RceptDate:        dt,
		StockCode:        stockCode,
		CorpName:         corpName,
		ReportName:       reportName,
		Action:           action,
		Shares:           shares,
		AmountKRW:        amount,
		StartDate:        startD,
		EndDate:          endD,
		CancelDate:       cancelD,
		IsThirdPartyOrEB: isThirdOrEB,
		IsAmendment:      isAmend,
	}
	return event.ParsedDisclosure{
		Family:      event.FamilyBuyback,
		RceptNo:     rceptNo,
		Supersedes:  supersedes,
		StockCode:   stockCode,
		ReportName:  reportName,
		EventDate:   dt,
		AvailableTs: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
		Detail:      doc,
	}, nil
}
