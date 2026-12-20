package rights

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"parangsae/internal/event"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

type MethodKind string

const (
	MethodShareholderAllotment MethodKind = "SHAREHOLDER_ALLOTMENT"
	MethodThirdParty           MethodKind = "THIRD_PARTY"
	MethodGeneralPublic        MethodKind = "GENERAL_PUBLIC"
	MethodUnknown              MethodKind = "UNKNOWN"
)

type RightsOfferingDoc struct {
	RceptNo          string
	RceptDate        timeline.Date
	StockCode        string
	CorpName         string
	ReportName       string
	Method           MethodKind
	NewShares        fixed.Qty
	IssuePrice       fixed.Price
	RecordDate       timeline.Date
	ExRightsDate     timeline.Date
	AllotRatioTicks  int64
	DiscountBps      fixed.Bps
	IsAmendment      bool
}

var (
	reNewShares  = regexp.MustCompile(`신주의\s*종류와\s*수[^0-9]{0,60}?([0-9][0-9,]{2,15})\s*주`)
	reIssuePrice = regexp.MustCompile(`(?:신주\s*(?:예정)?발행가액|예정발행가액|확정발행가액)[^0-9]{0,60}?([0-9][0-9,]{1,12})\s*원`)
	reRecordDate = regexp.MustCompile(`신주배정기준일[^0-9]{0,30}(20[0-9]{2})\s*(?:년|\.|-)\s*([0-9]{1,2})\s*(?:월|\.|-)\s*([0-9]{1,2})`)
	reAllotRatio = regexp.MustCompile(`1주당\s*신주배정주식수[^0-9]{0,30}([0-9]+(?:\.[0-9]{1,8})?)`)
	reDiscount   = regexp.MustCompile(`할인율[^0-9]{0,20}([0-9]+(?:\.[0-9]+)?)\s*%`)
)

type Parser struct{}

func (Parser) Family() event.Family { return event.FamilyRights }

func (Parser) Matches(reportName string) bool {
	return strings.Contains(reportName, "유상증자결정")
}

func (Parser) Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error) {
	doc, err := ParseRightsDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	return event.ParsedDisclosure{
		Family:     event.FamilyRights,
		RceptNo:    rceptNo,
		StockCode:  stockCode,
		ReportName: reportName,
		EventDate:  doc.RceptDate,
		Detail:     doc,
	}, nil
}

func ParseRightsDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (RightsOfferingDoc, error) {
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return RightsOfferingDoc{}, err
	}
	doc := RightsOfferingDoc{
		RceptNo:     rceptNo,
		RceptDate:   dt,
		StockCode:   stockCode,
		CorpName:    corpName,
		ReportName:  reportName,
		IsAmendment: strings.Contains(reportName, "기재정정"),
		Method:      classifyMethod(plainText),
	}
	if m := reNewShares.FindStringSubmatch(plainText); len(m) == 2 {
		if v, err := strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64); err == nil && v > 0 {
			doc.NewShares, _ = fixed.QtyFromInt(v)
		}
	}
	if m := reIssuePrice.FindStringSubmatch(plainText); len(m) == 2 {
		if v, err := strconv.ParseInt(strings.ReplaceAll(m[1], ",", ""), 10, 64); err == nil && v > 0 {
			doc.IssuePrice, _ = fixed.PriceFromInt(v)
		}
	}
	if m := reRecordDate.FindStringSubmatch(plainText); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if y >= 2000 && mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
			doc.RecordDate = timeline.MakeDate(y, time.Month(mo), d)
			doc.ExRightsDate = instrument.AddKRXTradingDays(doc.RecordDate, -1)
		}
	}
	if m := reAllotRatio.FindStringSubmatch(plainText); len(m) == 2 {
		if ticks, err := fixed.ParseDecimal(m[1]); err == nil && ticks > 0 {
			doc.AllotRatioTicks = ticks
		}
	}
	if m := reDiscount.FindStringSubmatch(plainText); len(m) == 2 {
		if ticks, err := fixed.ParseDecimal(m[1]); err == nil {
			if bps, err := fixed.MulDivFloor(ticks, 100, fixed.Scale); err == nil {
				doc.DiscountBps = fixed.NewBps(bps)
			}
		}
	}
	return doc, nil
}

func classifyMethod(txt string) MethodKind {
	switch {
	case strings.Contains(txt, "주주배정후 실권주 일반공모") || strings.Contains(txt, "주주배정증자") || strings.Contains(txt, "주주우선공모"):
		return MethodShareholderAllotment
	case strings.Contains(txt, "제3자배정"):
		return MethodThirdParty
	case strings.Contains(txt, "일반공모증자"):
		return MethodGeneralPublic
	default:
		return MethodUnknown
	}
}

func TheoreticalExRightsPrice(cumPrice, issuePrice fixed.Price, allotRatioTicks int64) (fixed.Price, error) {
	if cumPrice.IsZero() || allotRatioTicks <= 0 {
		return fixed.Price{}, fmt.Errorf("rights: invalid inputs for theoretical ex-rights price")
	}
	issuePart, err := fixed.MulDivFloor(issuePrice.Ticks(), allotRatioTicks, fixed.Scale)
	if err != nil {
		return fixed.Price{}, err
	}
	num, err := fixed.CheckedAdd(cumPrice.Ticks(), issuePart)
	if err != nil {
		return fixed.Price{}, err
	}
	den, err := fixed.CheckedAdd(fixed.Scale, allotRatioTicks)
	if err != nil {
		return fixed.Price{}, err
	}
	resTicks, err := fixed.MulDivFloor(num, fixed.Scale, den)
	if err != nil {
		return fixed.Price{}, err
	}
	return fixed.NewPrice(resTicks)
}
