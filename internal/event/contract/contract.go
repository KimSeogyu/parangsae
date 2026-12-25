package contract

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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
	SalesRatioBps     fixed.SignedBps
	StartDate         timeline.Date
	EndDate           timeline.Date
	IsTerminated      bool
	IsAmendment       bool
}

func (Doc) DisclosureFamily() event.Family { return event.FamilyContract }

type Parser struct{}

var (
	reContractAmtAnchor = event.LazyPattern(`(?:계\s*약\s*금\s*액|해\s*지\s*금\s*액)`)
	rePrevSalesAnchor   = event.LazyPattern(`최\s*근\s*매\s*출\s*액`)
	reRatioAnchor       = event.LazyPattern(`매\s*출\s*액\s*대\s*비`)
	rePeriodAnchor      = event.LazyPattern(`(?:계\s*약\s*기\s*간|계\s*약\s*시\s*작\s*일)`)
)

func (Parser) Family() event.Family { return event.FamilyContract }

func (Parser) Matches(reportName string) bool {
	if event.IsAttachmentOnlyAmendment(reportName) {
		return false
	}
	c := event.StripInlineSpaces(reportName)
	return strings.Contains(c, "단일판매") || strings.Contains(c, "공급계약")
}

func parseContractAmounts(plainText, wonUnit string) (int64, int64, bool) {
	var amt, prevSales int64
	var hasPrev bool
	if tail := event.AnchorTail(plainText, reContractAmtAnchor, 96); tail != "" {
		if v, ok := event.ParseWonKRW(tail, wonUnit); ok && v > 0 {
			amt = v
		}
	}
	if tail := event.AnchorTail(plainText, rePrevSalesAnchor, 96); tail != "" {
		if v, ok := event.ParseWonKRW(tail, wonUnit); ok && v > 0 {
			prevSales = v
			hasPrev = true
		}
	}
	return amt, prevSales, hasPrev
}

func parseSalesRatio(plainText string, amt, prevSales int64, hasPrev bool) fixed.SignedBps {
	if tail := event.AnchorTail(plainText, reRatioAnchor, 64); tail != "" {
		if b, ok := event.ParsePctBps(tail); ok {
			return b
		}
	}
	if hasPrev && prevSales > 0 {
		bpsVal, err := fixed.Int128FromRaw(amt).MulDivFloor(fixed.Int128FromRaw(fixed.BpsDenom), fixed.Int128FromRaw(prevSales))
		if err == nil {
			if bps, err := bpsVal.RawToInt64(); err == nil {
				return fixed.NewSignedBps(bps)
			}
		}
	}
	return fixed.SignedBps{}
}

func parseContractPeriod(plainText string) (timeline.Date, timeline.Date) {
	tail := event.AnchorTail(plainText, rePeriodAnchor, 128)
	if tail == "" {
		return timeline.Date{}, timeline.Date{}
	}
	startD, endD := event.ParseDateRange(tail)
	if startD.IsZero() {
		startD = event.ParseFirstDate(tail)
	}
	return startD, endD
}

func (Parser) Parse(in event.DisclosureInput) (event.ParsedDisclosure, error) {
	if !(Parser{}).Matches(in.ReportName) {
		return event.ParsedDisclosure{}, fmt.Errorf("contract: unsupported report_name %q", in.ReportName)
	}
	dt, err := timeline.ParseDate(in.RceptDt)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	wonUnit := event.DetectTableWonUnit(in.PlainText)
	amt, prevSales, hasPrev := parseContractAmounts(in.PlainText, wonUnit)
	ratioBps := parseSalesRatio(in.PlainText, amt, prevSales, hasPrev)
	startD, endD := parseContractPeriod(in.PlainText)
	compactTitle := event.StripInlineSpaces(in.ReportName)
	isTerm := strings.Contains(compactTitle, "해지") || event.HasUnnegatedKeyword(in.PlainText, []string{"계약해지", "공급계약해지"})
	isAmend := event.IsAmendmentTitle(in.ReportName)
	supersedes := ""
	if isAmend {
		supersedes = event.ExtractParentRceptNo(in.PlainText, in.RceptNo)
	}
	doc := Doc{
		RceptNo:           in.RceptNo,
		RceptDate:         dt,
		StockCode:         in.StockCode,
		CorpName:          in.CorpName,
		ReportName:        in.ReportName,
		ContractAmountKRW: amt,
		PrevSalesKRW:      prevSales,
		HasPrevSales:      hasPrev,
		SalesRatioBps:     ratioBps,
		StartDate:         startD,
		EndDate:           endD,
		IsTerminated:      isTerm,
		IsAmendment:       isAmend,
	}
	unread := ""
	if amt == 0 && !isTerm {
		unread = "contract_amount"
	}
	return event.ParsedDisclosure{
		Family:     event.FamilyContract,
		RceptNo:    in.RceptNo,
		Supersedes: supersedes,
		StockCode:  in.StockCode,
		ReportName: in.ReportName,
		EventDate:  dt,
		Unread:     unread,
		Detail:     doc,
	}, nil
}
