package buyback

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type ActionKind string

const (
	ActionAcquire        ActionKind = "acquire"
	ActionTrust          ActionKind = "trust"
	ActionTrustExtend    ActionKind = "trust_extend"
	ActionTrustTerminate ActionKind = "trust_terminate"
	ActionDispose        ActionKind = "dispose"
	ActionCancel         ActionKind = "cancel"
	ActionResult         ActionKind = "result"
)

type Doc struct {
	RceptNo          string
	RceptDate        timeline.Date
	StockCode        string
	CorpName         string
	ReportName       string
	Action           ActionKind
	Shares           int64
	OtherShares      int64
	AmountKRW        int64
	StartDate        timeline.Date
	EndDate          timeline.Date
	CancelDate       timeline.Date
	Disposal         DisposalShares
	IsThirdPartyOrEB bool
	IsAmendment      bool
}

type Parser struct{}

var (
	sharesLabel = event.NewFormLabel("소각할 주식의 종류와 수", "소각할 주식수", "소각할 주식", "취득예정주식수", "취득예정주식", "처분예정주식수", "처분예정주식", "해지예정주식수", "해지예정주식", "취득주식수", "처분주식수")
	amountLabel = event.NewFormLabel("취득예정금액", "처분예정금액", "소각예정금액", "계약금액", "취득금액", "처분금액")
	periodLabel = event.NewFormLabel("취득예상기간", "취득예정기간", "처분예정기간", "해지 전 계약기간", "계약기간", "소각을 위한 자기주식 취득 예정기간", "취득기간", "처분기간")

	rePeriod       = event.LazyPattern(`^[\s|:]*(?:시\s*작\s*일[\s|:]*)?` + event.YMDCapturePat + `[\s|]*(?:~|-|∼|～|부터|종\s*료\s*일)[\s|:]*` + event.YMDCapturePat)
	reCancelAnchor = event.LazyPattern(`(?:소\s*각\s*예\s*정\s*일|소\s*각\s*일)`)
)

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
		return classifyTrustAction(compact), true
	case strings.Contains(compact, "취득"):
		return ActionAcquire, true
	default:
		return "", false
	}
}

func classifyTrustAction(compact string) ActionKind {
	switch {
	case strings.Contains(compact, "해지"):
		return ActionTrustTerminate
	case strings.Contains(compact, "연장결정"):
		return ActionTrustExtend
	default:
		return ActionTrust
	}
}

func amendedTrustAction(action ActionKind, plainText string) ActionKind {
	if action == ActionTrust && strings.Contains(event.StripInlineSpaces(event.AmendedFilingTitle(plainText)), "연장결정") {
		return ActionTrustExtend
	}
	return action
}

func (Parser) Matches(reportName string) bool {
	_, ok := classifyAction(reportName)
	return ok && !event.IsAttachmentOnlyAmendment(reportName)
}

func readPeriod(form string) (timeline.Date, timeline.Date) {
	tail, ok := periodLabel.Tail(form)
	if !ok {
		return timeline.Date{}, timeline.Date{}
	}
	m := rePeriod.FindStringSubmatch(tail)
	if len(m) != 7 {
		return timeline.Date{}, timeline.Date{}
	}
	return event.ParseStrictYMD(m[1], m[2], m[3]), event.ParseStrictYMD(m[4], m[5], m[6])
}

func readCancelDate(form string) timeline.Date {
	if tail := event.AnchorTail(form, reCancelAnchor, 96); tail != "" {
		return event.ParseFirstDate(tail)
	}
	return timeline.Date{}
}

func unreadTerms(action ActionKind, shares, amount event.FormNumber) string {
	switch action {
	case ActionAcquire, ActionDispose, ActionCancel:
		if shares.Value > 0 || amount.Value > 0 {
			return ""
		}
		return event.UnreadFields(event.FieldRead{Name: "shares", Read: shares.Read}, event.FieldRead{Name: "amount", Read: amount.Read})
	case ActionTrust:
		return event.UnreadFields(event.FieldRead{Name: "amount", Read: amount.Read})
	default:
		return ""
	}
}

func (Parser) Parse(in event.DisclosureInput) (event.ParsedDisclosure, error) {
	action, ok := classifyAction(in.ReportName)
	if !ok {
		return event.ParsedDisclosure{}, fmt.Errorf("buyback: unsupported report_name %q", in.ReportName)
	}
	dt, err := timeline.ParseDate(in.RceptDt)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	form := event.MainForm(in.PlainText)
	shares, otherShares := sharesLabel.ReadShares(form)
	amount := amountLabel.ReadWon(form)
	isAmend := event.IsAmendmentTitle(in.ReportName)
	supersedes := ""
	if isAmend {
		supersedes = event.ExtractParentRceptNo(in.PlainText, in.RceptNo)
		action = amendedTrustAction(action, in.PlainText)
	}
	doc := Doc{
		RceptNo:     in.RceptNo,
		RceptDate:   dt,
		StockCode:   in.StockCode,
		CorpName:    in.CorpName,
		ReportName:  in.ReportName,
		Action:      action,
		Shares:      shares.Value,
		OtherShares: otherShares.Value,
		AmountKRW:   amount.Value,
		CancelDate:  readCancelDate(form),
		IsAmendment: isAmend,
	}
	doc.StartDate, doc.EndDate = readPeriod(form)
	if action == ActionDispose {
		disposal, hasMethodRows := readDisposalShares(form)
		doc.Disposal = disposal
		doc.IsThirdPartyOrEB = movesSharesToOutsider(in.PlainText, form, disposal, hasMethodRows)
	}
	return event.ParsedDisclosure{
		Family:      event.FamilyBuyback,
		RceptNo:     in.RceptNo,
		Supersedes:  supersedes,
		StockCode:   in.StockCode,
		ReportName:  in.ReportName,
		EventDate:   dt,
		AvailableTs: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
		Unread:      unreadTerms(action, shares, amount),
		Detail:      doc,
	}, nil
}
