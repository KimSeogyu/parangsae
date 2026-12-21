package contract

import (
	"fmt"
	"regexp"
	"strings"

	"parangsae/internal/event"
	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

type Doc struct {
	RceptNo           string
	RceptDate         timeline.Date
	StockCode         string
	CorpName          string
	ReportName        string
	ContractAmountKRW int64
	PrevSalesKRW      int64
	HasPrevSales      bool
	SalesRatioBps     fixed.Bps
	StartDate         timeline.Date
	EndDate           timeline.Date
	IsTerminated      bool
	IsAmendment       bool
}

type Parser struct{}

var (
	reContractAmtAnchor = regexp.MustCompile(`(?:계\s*약\s*금\s*액|해\s*지\s*금\s*액)`)
	rePrevSalesAnchor   = regexp.MustCompile(`최\s*근\s*매\s*출\s*액`)
	reRatioAnchor       = regexp.MustCompile(`매\s*출\s*액\s*대\s*비`)
	rePeriodAnchor      = regexp.MustCompile(`(?:계\s*약\s*기\s*간|계\s*약\s*시\s*작\s*일)`)
)

func (Parser) Family() event.Family { return event.FamilyContract }

func (Parser) Matches(reportName string) bool {
	c := event.StripInlineSpaces(reportName)
	return strings.Contains(c, "단일판매") || strings.Contains(c, "공급계약")
}

func (Parser) Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error) {
	if !(Parser{}).Matches(reportName) {
		return event.ParsedDisclosure{}, fmt.Errorf("contract: unsupported report_name %q", reportName)
	}
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	wonUnit := event.DetectTableWonUnit(plainText)
	var amt, prevSales int64
	var hasPrev bool
	if tail := event.AnchorTail(plainText, reContractAmtAnchor, 96); tail != "" {
		if v, ok := event.ParseWonKRW(tail, wonUnit); ok {
			amt = v
		}
	}
	if tail := event.AnchorTail(plainText, rePrevSalesAnchor, 96); tail != "" {
		if v, ok := event.ParseWonKRW(tail, wonUnit); ok && v > 0 {
			prevSales = v
			hasPrev = true
		}
	}
	var ratioBps fixed.Bps
	hasRatio := false
	if tail := event.AnchorTail(plainText, reRatioAnchor, 64); tail != "" {
		if b, ok := event.ParsePctBps(tail); ok {
			ratioBps = b
			hasRatio = true
		}
	}
	if !hasRatio && hasPrev && prevSales > 0 {
		if b, err := fixed.MulDivFloor(amt, fixed.BpsDenom, prevSales); err == nil {
			ratioBps = fixed.NewBps(b)
		}
	}
	var startD, endD timeline.Date
	if tail := event.AnchorTail(plainText, rePeriodAnchor, 128); tail != "" {
		startD, endD = event.ParseDateRange(tail)
		if startD.IsZero() {
			startD = event.ParseFirstDate(tail)
		}
	}
	compactTitle := event.StripInlineSpaces(reportName)
	compactBody := event.StripInlineSpaces(plainText)
	isTerm := strings.Contains(compactTitle, "해지") || strings.Contains(compactBody, "계약해지")
	isAmend := event.IsAmendmentTitle(reportName)
	supersedes := ""
	if isAmend {
		supersedes = event.ExtractParentRceptNo(plainText, rceptNo)
	}
	doc := Doc{
		RceptNo:           rceptNo,
		RceptDate:         dt,
		StockCode:         stockCode,
		CorpName:          corpName,
		ReportName:        reportName,
		ContractAmountKRW: amt,
		PrevSalesKRW:      prevSales,
		HasPrevSales:      hasPrev,
		SalesRatioBps:     ratioBps,
		StartDate:         startD,
		EndDate:           endD,
		IsTerminated:      isTerm,
		IsAmendment:       isAmend,
	}
	return event.ParsedDisclosure{
		Family:      event.FamilyContract,
		RceptNo:     rceptNo,
		Supersedes:  supersedes,
		StockCode:   stockCode,
		ReportName:  reportName,
		EventDate:   dt,
		AvailableTs: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
		Detail:      doc,
	}, nil
}
