package tender

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type ConditionKind string

const (
	ConditionUnconditionalFull    ConditionKind = "UNCONDITIONAL_FULL"
	ConditionConditionalMinCancel ConditionKind = "CONDITIONAL_MIN_CANCEL"
	ConditionPartialProRata       ConditionKind = "PARTIAL_PRORATA"
	ConditionUnknown              ConditionKind = "UNKNOWN"
)

type OfferDoc struct {
	RceptNo      string
	RceptDate    timeline.Date
	StockCode    string
	CorpName     string
	ReportName   string
	IsCash       bool
	IsShareSwap  bool
	IsPreferred  bool
	OfferPrice   fixed.Int128
	TargetShares fixed.Int128
	TargetPctBps fixed.Bps
	Condition    ConditionKind
	StartDate    timeline.Date
	EndDate      timeline.Date
	SettleDate   timeline.Date
	IsAmendment  bool
}

func (OfferDoc) DisclosureFamily() event.Family { return event.FamilyTender }

type ResultDoc struct {
	RceptNo        string
	RceptDate      timeline.Date
	StockCode      string
	CorpName       string
	ReportName     string
	OfferPrice     fixed.Int128
	TargetShares   fixed.Int128
	TenderedShares fixed.Int128
	BoughtShares   fixed.Int128
	WasCancelled   bool
	IsAmendment    bool
}

func (ResultDoc) DisclosureFamily() event.Family { return event.FamilyTender }

type tenderDocMeta struct {
	rceptNo    string
	rceptDate  timeline.Date
	stockCode  string
	corpName   string
	reportName string
}

type Parser struct{}

func (Parser) Family() event.Family { return event.FamilyTender }

func (Parser) Matches(reportName string) bool {
	if event.IsAttachmentOnlyAmendment(reportName) {
		return false
	}
	return strings.Contains(reportName, "공개매수신고서") ||
		strings.Contains(reportName, "공개매수정정신고서") ||
		strings.Contains(reportName, "공개매수결과보고서") ||
		strings.Contains(reportName, "공개매수철회신고서")
}

func (Parser) Parse(in event.DisclosureInput) (event.ParsedDisclosure, error) {
	if isResultOrWithdrawalReport(in.ReportName) {
		doc, err := ParseResultDoc(in)
		if err != nil {
			return event.ParsedDisclosure{}, err
		}
		return event.ParsedDisclosure{
			Family:     event.FamilyTender,
			RceptNo:    in.RceptNo,
			Supersedes: event.ExtractParentRceptNo(in.PlainText, in.RceptNo),
			StockCode:  in.StockCode,
			ReportName: in.ReportName,
			EventDate:  doc.RceptDate,
			Detail:     doc,
		}, nil
	}
	doc, err := ParseOfferDoc(in)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	var supersedes string
	if doc.IsAmendment || event.IsAmendmentTitle(in.ReportName) {
		supersedes = event.ExtractParentRceptNo(in.PlainText, in.RceptNo)
	}
	return event.ParsedDisclosure{
		Family:     event.FamilyTender,
		RceptNo:    in.RceptNo,
		Supersedes: supersedes,
		StockCode:  in.StockCode,
		ReportName: in.ReportName,
		EventDate:  doc.RceptDate,
		Detail:     doc,
	}, nil
}

func ParseOfferDoc(in event.DisclosureInput) (OfferDoc, error) {
	dt, err := timeline.ParseDate(in.RceptDt)
	if err != nil {
		return OfferDoc{}, err
	}
	meta := tenderDocMeta{
		rceptNo:    in.RceptNo,
		rceptDate:  dt,
		stockCode:  in.StockCode,
		corpName:   in.CorpName,
		reportName: in.ReportName,
	}
	mainBody, fallbackAfter := splitTenderAmendmentSections(in.ReportName, in.PlainText)
	doc := parseOfferFields(meta, mainBody)
	if fallbackAfter != "" {
		mergeOfferFallback(&doc, parseOfferFields(meta, fallbackAfter))
	}
	return doc, nil
}

func mergeOfferFallback(doc *OfferDoc, fb OfferDoc) {
	if !doc.IsCash && !doc.IsShareSwap {
		doc.IsCash, doc.IsShareSwap = fb.IsCash, fb.IsShareSwap
	}
	if doc.OfferPrice.IsZero() {
		doc.OfferPrice = fb.OfferPrice
	}
	if doc.TargetShares.IsZero() {
		doc.TargetShares = fb.TargetShares
	}
	if doc.TargetPctBps.Int64() == 0 {
		doc.TargetPctBps = fb.TargetPctBps
	}
	if (doc.StartDate.IsZero() || doc.EndDate.IsZero()) && !fb.StartDate.IsZero() && !fb.EndDate.IsZero() {
		doc.StartDate, doc.EndDate = fb.StartDate, fb.EndDate
	}
	if doc.SettleDate.IsZero() {
		doc.SettleDate = fb.SettleDate
	}
	if doc.Condition == ConditionUnknown {
		doc.Condition = fb.Condition
	}
}

func parseOfferFields(meta tenderDocMeta, body string) OfferDoc {
	doc := OfferDoc{
		RceptNo:     meta.rceptNo,
		RceptDate:   meta.rceptDate,
		StockCode:   meta.stockCode,
		CorpName:    meta.corpName,
		ReportName:  meta.reportName,
		IsAmendment: isTenderAmendment(meta.reportName),
		Condition:   ConditionUnknown,
	}
	doc.IsCash, doc.IsShareSwap = detectSettlementMedium(body)
	tables := &offerTables{body: body}
	doc.IsPreferred = detectIsPreferred(meta.reportName, meta.stockCode, tables)

	tbl := tables.forClass(doc.IsPreferred)
	if tbl.hasPrice && !tbl.price.IsZero() {
		doc.OfferPrice = tbl.price
	} else {
		doc.OfferPrice = extractOfferPriceForClass(body, doc.IsPreferred)
	}
	if tbl.hasQty && !tbl.qty.IsZero() {
		doc.TargetShares = tbl.qty
	} else {
		doc.TargetShares = extractTargetSharesForClass(body, doc.IsPreferred)
	}

	doc.TargetPctBps = extractTargetPctBps(body)
	doc.StartDate, doc.EndDate = extractTenderPeriod(body)
	doc.SettleDate = extractSettleDate(body)
	doc.Condition = classifyCondition(body)
	readOfferSummary(body).overrideStatedFields(&doc, body)
	return doc
}

func extractTargetPctBps(body string) fixed.Bps {
	m := reTargetPct.FindStringSubmatch(body)
	if len(m) != 2 {
		return fixed.Bps{}
	}
	if sb, ok := pctToBps(m[1]); ok {
		if b, err := fixed.NewBps(sb.Int64()); err == nil {
			return b
		}
	}
	return fixed.Bps{}
}

func ParseResultDoc(in event.DisclosureInput) (ResultDoc, error) {
	rceptNo, rceptDt, stockCode, corpName, reportName, plainText := in.RceptNo, in.RceptDt, in.StockCode, in.CorpName, in.ReportName, in.PlainText
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return ResultDoc{}, err
	}
	meta := tenderDocMeta{
		rceptNo:    rceptNo,
		rceptDate:  dt,
		stockCode:  stockCode,
		corpName:   corpName,
		reportName: reportName,
	}
	mainBody, fallbackAfter := splitTenderAmendmentSections(reportName, plainText)
	doc, hasBoughtMain := parseResultFields(meta, mainBody)
	if fallbackAfter != "" {
		fb, _ := parseResultFields(meta, fallbackAfter)
		mergeResultFallback(&doc, fb, hasBoughtMain)
		doc.WasCancelled = detectWasCancelled(reportName, mainBody+"\n"+fallbackAfter, doc.TenderedShares, doc.BoughtShares)
	}
	return doc, nil
}

func mergeResultFallback(doc *ResultDoc, fb ResultDoc, hasBoughtMain bool) {
	if doc.OfferPrice.IsZero() {
		doc.OfferPrice = fb.OfferPrice
	}
	if doc.TargetShares.IsZero() {
		doc.TargetShares = fb.TargetShares
	}
	if doc.TenderedShares.IsZero() {
		doc.TenderedShares = fb.TenderedShares
	}
	if doc.BoughtShares.IsZero() && !hasBoughtMain {
		doc.BoughtShares = fb.BoughtShares
	}
}

func parseResultFields(meta tenderDocMeta, body string) (ResultDoc, bool) {
	wantPref := isPreferredKRXCode(meta.stockCode) || strings.Contains(meta.reportName, "우선주") || strings.Contains(meta.reportName, "종류주")
	res := extractMultiColResultQtys(body, wantPref)
	hasBought := res.ok
	tQty, tendQty, bQty := res.target, res.tendered, res.bought
	if !res.ok {
		tQty, _ = extractShareMetricWithPresence(body, reTargetQtyAnchor, []string{"최소", "최소 "}, false)
		tendQty, _ = extractShareMetricWithPresence(body, reTenderedQtyAnchor, nil, true)
		bQty, hasBought = extractShareMetricWithPresence(body, reBoughtQtyAnchor, []string{"최소", "최소 ", "예정", "예정 ", "목표", "목표 "}, true)
	}
	offerPx := extractOfferPriceForClass(body, wantPref)
	tbl := extractMultiColOfferTable(body, wantPref)
	if tbl.hasPrice && !tbl.price.IsZero() {
		offerPx = tbl.price
	}
	if tQty.IsZero() && tbl.hasQty {
		tQty = tbl.qty
	}
	doc := ResultDoc{
		RceptNo:        meta.rceptNo,
		RceptDate:      meta.rceptDate,
		StockCode:      meta.stockCode,
		CorpName:       meta.corpName,
		ReportName:     meta.reportName,
		OfferPrice:     offerPx,
		TargetShares:   tQty,
		TenderedShares: tendQty,
		BoughtShares:   bQty,
		IsAmendment:    isTenderAmendment(meta.reportName),
	}
	doc.WasCancelled = detectWasCancelled(meta.reportName, body, doc.TenderedShares, doc.BoughtShares)
	return doc, hasBought
}

func isTenderAmendment(reportName string) bool {
	return strings.Contains(reportName, "기재정정") ||
		strings.Contains(reportName, "첨부정정") ||
		strings.Contains(reportName, "정정신고서")
}

func isResultOrWithdrawalReport(reportName string) bool {
	return strings.Contains(reportName, "공개매수결과보고서") ||
		strings.Contains(reportName, "공개매수철회신고서") ||
		strings.Contains(reportName, "결과") ||
		strings.Contains(reportName, "철회")
}

func DiscountBps(offerPrice, marketPrice fixed.Int128) (fixed.SignedBps, error) {
	if marketPrice.IsZero() {
		return fixed.SignedBps{}, fmt.Errorf("tender: zero market price")
	}
	diff, err := offerPrice.Sub(marketPrice)
	if err != nil {
		return fixed.SignedBps{}, err
	}
	bpsVal, err := diff.MulDivFloor(fixed.Int128FromRaw(fixed.BpsDenom), marketPrice)
	if err != nil {
		return fixed.SignedBps{}, err
	}
	bps, err := bpsVal.RawToInt64()
	if err != nil {
		return fixed.SignedBps{}, err
	}
	return fixed.NewSignedBps(bps), nil
}
