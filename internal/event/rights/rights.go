package rights

import (
	"fmt"
	"strings"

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
	RceptNo         string
	RceptDate       timeline.Date
	StockCode       string
	CorpName        string
	ReportName      string
	Method          MethodKind
	NewShares       fixed.Qty
	IssuePrice      fixed.Price
	RecordDate      timeline.Date
	ExRightsDate    timeline.Date
	AllotRatioTicks int64
	DiscountBps     fixed.Bps
	IsPreferred     bool
	IsAmendment     bool
	IsWithdrawn     bool
}

type rightsDocMeta struct {
	rceptNo     string
	rceptDate   timeline.Date
	stockCode   string
	corpName    string
	reportName  string
	isAmend     bool
	isWithdrawn bool
}

type Parser struct{}

var recordDateLabel = event.NewFormLabel("신주배정기준일")

func (Parser) Family() event.Family { return event.FamilyRights }

func (Parser) Matches(reportName string) bool {
	if event.IsAttachmentOnlyAmendment(reportName) {
		return false
	}
	return strings.Contains(reportName, "유상증자결정")
}

func (Parser) Parse(in event.DisclosureInput) (event.ParsedDisclosure, error) {
	doc, err := ParseRightsDoc(in)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	var supersedes string
	if doc.IsAmendment || doc.IsWithdrawn || event.IsAmendmentTitle(in.ReportName) {
		supersedes = event.ExtractParentRceptNo(in.PlainText, in.RceptNo)
	}
	return event.ParsedDisclosure{
		Family:     event.FamilyRights,
		RceptNo:    in.RceptNo,
		Supersedes: supersedes,
		StockCode:  in.StockCode,
		ReportName: in.ReportName,
		EventDate:  doc.RceptDate,
		Unread:     unreadTerms(doc, in.PlainText),
		Detail:     doc,
	}, nil
}

func unreadTerms(doc RightsOfferingDoc, plainText string) string {
	if doc.IsWithdrawn {
		return ""
	}
	readsRecordDate := doc.Method != MethodShareholderAllotment || !doc.RecordDate.IsZero() || recordDateLabel.StatesNone(event.RestatedBody(plainText))
	return event.UnreadFields(
		event.FieldRead{Name: "method", Read: doc.Method != MethodUnknown},
		event.FieldRead{Name: "record_date", Read: readsRecordDate},
	)
}

func ComputeKRXExRightsDate(recordDate timeline.Date) timeline.Date {
	return instrument.KRXExRightsDate(recordDate)
}

func ParseRightsDoc(in event.DisclosureInput) (RightsOfferingDoc, error) {
	rceptNo, rceptDt, stockCode, corpName, reportName, plainText := in.RceptNo, in.RceptDt, in.StockCode, in.CorpName, in.ReportName, in.PlainText
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return RightsOfferingDoc{}, err
	}
	isAmend := isRightsAmendmentTitle(reportName)
	mainBody, fallbackAfter := splitRightsAmendmentSections(plainText)
	meta := rightsDocMeta{
		rceptNo:    rceptNo,
		rceptDate:  dt,
		stockCode:  stockCode,
		corpName:   corpName,
		reportName: reportName,
		isAmend:    isAmend,
	}
	meta.isWithdrawn = detectRightsWithdrawn(meta, plainText, mainBody, fallbackAfter)
	doc := parseRightsFields(meta, mainBody)
	if fallbackAfter != "" {
		mergeRightsFallback(&doc, parseRightsFields(meta, fallbackAfter))
	}
	return doc, nil
}

func isRightsAmendmentTitle(reportName string) bool {
	return strings.Contains(reportName, "기재정정") ||
		strings.Contains(reportName, "발행조건확정") ||
		strings.Contains(reportName, "첨부정정")
}

func detectRightsWithdrawn(meta rightsDocMeta, plainText, mainBody, fallbackAfter string) bool {
	if strings.Contains(meta.reportName, "철회") {
		return true
	}
	if !meta.isAmend {
		return false
	}
	withdrawCheckText := mainBody
	if fallbackAfter != "" {
		withdrawCheckText = mainBody + "\n" + fallbackAfter
	}
	if hasRightsWithdrawalPhrase(withdrawCheckText) {
		return true
	}
	return fallbackAfter == "" && hasRightsWithdrawalPhrase(plainText)
}

func mergeRightsFallback(doc *RightsOfferingDoc, fb RightsOfferingDoc) {
	if doc.Method == MethodUnknown {
		doc.Method = fb.Method
	}
	if doc.NewShares.IsZero() && !fb.NewShares.IsZero() {
		doc.NewShares = fb.NewShares
		if fb.IsPreferred {
			doc.IsPreferred = true
		}
	}
	if doc.IssuePrice.IsZero() {
		doc.IssuePrice = fb.IssuePrice
	}
	if doc.RecordDate.IsZero() && !fb.RecordDate.IsZero() {
		doc.RecordDate = fb.RecordDate
		doc.ExRightsDate = fb.ExRightsDate
	}
	if doc.AllotRatioTicks == 0 {
		doc.AllotRatioTicks = fb.AllotRatioTicks
	}
	if doc.DiscountBps.Int64() == 0 {
		doc.DiscountBps = fb.DiscountBps
	}
}

func parseRightsFields(meta rightsDocMeta, body string) RightsOfferingDoc {
	doc := RightsOfferingDoc{
		RceptNo:     meta.rceptNo,
		RceptDate:   meta.rceptDate,
		StockCode:   meta.stockCode,
		CorpName:    meta.corpName,
		ReportName:  meta.reportName,
		Method:      classifyMethod(body),
		IsPreferred: isPreferredKRXCode(meta.stockCode) || strings.Contains(meta.reportName, "우선주") || strings.Contains(meta.reportName, "종류주"),
		IsAmendment: meta.isAmend,
		IsWithdrawn: meta.isWithdrawn,
	}
	newShares, tablePref := extractNewSharesAndPreferred(body, doc.IsPreferred)
	doc.NewShares = newShares
	if tablePref {
		doc.IsPreferred = true
	}
	doc.IssuePrice = extractIssuePrice(body, doc.IsPreferred)
	doc.RecordDate, doc.ExRightsDate = extractRecordAndExRightsDate(body)
	doc.AllotRatioTicks = extractAllotRatioTicks(body, doc.IsPreferred)
	doc.DiscountBps = extractDiscountBps(body)
	return doc
}

func extractRecordAndExRightsDate(body string) (timeline.Date, timeline.Date) {
	for _, loc := range reRecordDateAnchor.FindAllStringIndex(body, -1) {
		win := sliceRunes(body[loc[1]:], 60)
		m := reRecordDateTail.FindStringSubmatch(win)
		if len(m) != 4 {
			continue
		}
		if recDt := parseStrictYMD(m[1], m[2], m[3]); !recDt.IsZero() {
			return recDt, ComputeKRXExRightsDate(recDt)
		}
	}
	return timeline.Date{}, timeline.Date{}
}

func extractDiscountBps(body string) fixed.Bps {
	m := reDiscount.FindStringSubmatch(body)
	if len(m) != 2 {
		return fixed.Bps{}
	}
	ticks, err := fixed.ParseDecimal(truncateDecimal8(m[1]))
	if err != nil {
		return fixed.Bps{}
	}
	bps, err := fixed.MulDivFloor(ticks, 100, fixed.Scale)
	if err != nil {
		return fixed.Bps{}
	}
	return fixed.NewBps(bps)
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
