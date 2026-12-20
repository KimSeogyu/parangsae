package tender

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"parangsae/internal/event"
	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

type ConditionKind string

const (
	ConditionUnconditionalFull    ConditionKind = "UNCONDITIONAL_FULL"
	ConditionConditionalMinCancel ConditionKind = "CONDITIONAL_MIN_CANCEL"
	ConditionPartialProRata       ConditionKind = "PARTIAL_PRORATA"
	ConditionUnknown              ConditionKind = "UNKNOWN"
)

type OfferDoc struct {
	RceptNo       string
	RceptDate     timeline.Date
	StockCode     string
	CorpName      string
	ReportName    string
	IsCash        bool
	IsShareSwap   bool
	IsPreferred   bool
	OfferPrice    fixed.Price
	TargetShares  fixed.Qty
	TargetPctBps  fixed.Bps
	Condition     ConditionKind
	StartDate     timeline.Date
	EndDate       timeline.Date
	SettleDate    timeline.Date
	IsAmendment   bool
}

type ResultDoc struct {
	RceptNo        string
	RceptDate      timeline.Date
	StockCode      string
	OfferPrice     fixed.Price
	TargetShares   fixed.Qty
	TenderedShares fixed.Qty
	BoughtShares   fixed.Qty
	WasCancelled   bool
}

var (
	reOfferPrice = regexp.MustCompile(`(?:매\s*수\s*가\s*격|공개매수가격)[^0-9]{0,80}?([0-9][0-9,]{1,12})\s*원`)
	rePerShare   = regexp.MustCompile(`(?:1\s*주\s*당|주\s*당)\s*([0-9][0-9,]{1,12})\s*원`)
	reTargetQty  = regexp.MustCompile(`(?:매\s*수\s*예\s*정\s*수\s*량|예\s*정\s*수\s*량)[^0-9]{0,80}?([0-9][0-9,]{2,15})\s*주`)
	reTargetPct  = regexp.MustCompile(`발행주식\s*총수의\s*([0-9]+(?:\.[0-9]+)?)\s*%`)
	reDateRange  = regexp.MustCompile(`(20[0-9]{2})\s*(?:년|\.)\s*([0-9]{1,2})\s*(?:월|\.)\s*([0-9]{1,2})\s*일?\.?\s*[-~∼～]\s*(20[0-9]{2})\s*(?:년|\.)\s*([0-9]{1,2})\s*(?:월|\.)\s*([0-9]{1,2})`)
	reSettleDate = regexp.MustCompile(`결\s*제\s*일[^0-9]{0,20}(20[0-9]{2})\s*(?:년|\.)\s*([0-9]{1,2})\s*(?:월|\.)\s*([0-9]{1,2})`)
)

type Parser struct{}

func (Parser) Family() event.Family { return event.FamilyTender }

func (Parser) Matches(reportName string) bool {
	return strings.Contains(reportName, "공개매수신고서")
}

func (Parser) Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error) {
	doc, err := ParseOfferDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	return event.ParsedDisclosure{
		Family:     event.FamilyTender,
		RceptNo:    rceptNo,
		StockCode:  stockCode,
		ReportName: reportName,
		EventDate:  doc.RceptDate,
		Detail:     doc,
	}, nil
}

func ParseOfferDoc(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (OfferDoc, error) {
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return OfferDoc{}, err
	}
	doc := OfferDoc{
		RceptNo:     rceptNo,
		RceptDate:   dt,
		StockCode:   stockCode,
		CorpName:    corpName,
		ReportName:  reportName,
		IsAmendment: strings.Contains(reportName, "기재정정"),
		Condition:   ConditionUnknown,
	}
	doc.IsShareSwap = strings.Contains(plainText, "현물출자") || strings.Contains(plainText, "유상증자 신주") || strings.Contains(plainText, "교환비율")
	doc.IsCash = !doc.IsShareSwap && (strings.Contains(plainText, "현금") || strings.Contains(plainText, "원"))
	doc.IsPreferred = strings.Contains(reportName, "우선주") || strings.Contains(plainText, "종류주식")

	if m := reOfferPrice.FindStringSubmatch(plainText); len(m) == 2 {
		if v, err := parseCommaInt(m[1]); err == nil && v > 0 {
			doc.OfferPrice, _ = fixed.PriceFromInt(v)
		}
	} else if m := rePerShare.FindStringSubmatch(plainText); len(m) == 2 {
		if v, err := parseCommaInt(m[1]); err == nil && v > 0 {
			doc.OfferPrice, _ = fixed.PriceFromInt(v)
		}
	}
	if m := reTargetQty.FindStringSubmatch(plainText); len(m) == 2 {
		if v, err := parseCommaInt(m[1]); err == nil && v > 0 {
			doc.TargetShares, _ = fixed.QtyFromInt(v)
		}
	}
	if m := reTargetPct.FindStringSubmatch(plainText); len(m) == 2 {
		if ticks, err := fixed.ParseDecimal(m[1]); err == nil {
			bps, err := fixed.MulDivFloor(ticks, 100, fixed.Scale)
			if err == nil {
				doc.TargetPctBps = fixed.NewBps(bps)
			}
		}
	}
	if m := reDateRange.FindStringSubmatch(plainText); len(m) == 7 {
		doc.StartDate = parseYMD(m[1], m[2], m[3])
		doc.EndDate = parseYMD(m[4], m[5], m[6])
	}
	if m := reSettleDate.FindStringSubmatch(plainText); len(m) == 4 {
		doc.SettleDate = parseYMD(m[1], m[2], m[3])
	}
	doc.Condition = classifyCondition(plainText)
	return doc, nil
}

func classifyCondition(txt string) ConditionKind {
	hasProRata := strings.Contains(txt, "안분비례")
	hasCancelCond := strings.Contains(txt, "응모주식수가 매수예정수량에 미달") &&
		(strings.Contains(txt, "전부 매수하지 아니") || strings.Contains(txt, "매수하지 않을") || strings.Contains(txt, "취소"))
	hasUncondAll := strings.Contains(txt, "응모주식수 전부를 매수") || strings.Contains(txt, "제한 없이 전부 매수") ||
		(strings.Contains(txt, "미달") && strings.Contains(txt, "전부 매수") && !hasCancelCond)
	switch {
	case hasCancelCond:
		return ConditionConditionalMinCancel
	case hasUncondAll && !hasProRata:
		return ConditionUnconditionalFull
	case hasProRata:
		return ConditionPartialProRata
	case hasUncondAll:
		return ConditionUnconditionalFull
	default:
		return ConditionUnknown
	}
}

func DiscountBps(offerPrice, marketPrice fixed.Price) (fixed.Bps, error) {
	if marketPrice.IsZero() {
		return fixed.Bps{}, fmt.Errorf("tender: zero market price")
	}
	diff := offerPrice.Ticks() - marketPrice.Ticks()
	bps, err := fixed.MulDivFloor(diff, fixed.BpsDenom, marketPrice.Ticks())
	if err != nil {
		return fixed.Bps{}, err
	}
	return fixed.NewBps(bps), nil
}

func parseCommaInt(s string) (int64, error) {
	return strconv.ParseInt(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), 10, 64)
}

func parseYMD(ys, ms, ds string) timeline.Date {
	y, _ := strconv.Atoi(ys)
	m, _ := strconv.Atoi(ms)
	d, _ := strconv.Atoi(ds)
	if y < 2000 || m < 1 || m > 12 || d < 1 || d > 31 {
		return timeline.Date{}
	}
	return timeline.MakeDate(y, time.Month(m), d)
}
