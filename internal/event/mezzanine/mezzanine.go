package mezzanine

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type BondKind string

const (
	BondCB BondKind = "CB"
	BondBW BondKind = "BW"
	BondEB BondKind = "EB"
)

type EventKind string

const (
	EventIssue   EventKind = "issue"
	EventRefix   EventKind = "refix"
	EventConvert EventKind = "convert"
	EventRetire  EventKind = "retire"
	EventResale  EventKind = "resale"
)

type Doc struct {
	RceptNo         string
	RceptDate       timeline.Date
	StockCode       string
	CorpName        string
	ReportName      string
	Bond            BondKind
	Kind            EventKind
	PrincipalKRW    int64
	ConversionPrice int64
	PrevPrice       int64
	FloorPrice      int64
	FloorRefixBps   fixed.Bps
	NewShares       int64
	ListingDate     timeline.Date
	IsUpwardRefix   bool
	IsAmendment     bool
}

func (Doc) DisclosureFamily() event.Family { return event.FamilyMezzanine }

type Parser struct{}

var (
	principalLabel       = event.NewFormLabel("사채의 권면(전자등록)총액", "사채의 권면총액", "사채권면총액", "권면(전자등록)총액", "권면총액", "발행총액")
	conversionPriceLabel = event.NewFormLabel("보고일 현재 전환가액", "보고일 현재 행사가액", "보고일 현재 교환가액", "전환가액", "행사가액", "교환가액")
	floorPriceLabel      = event.NewFormLabel("최저 조정가액")
	newSharesLabel       = buildNewSharesLabel()

	reUnderlyingShares = event.LazyPattern(`(?:발\s*행\s*할\s*주\s*식|교\s*환\s*대\s*상)[\s|]*종\s*류[\s|]*[^\n]*\n[\s|]*주\s*식\s*수`)
	reListingAnchor    = event.LazyPattern(`(?:상\s*장\s*예\s*정\s*일|신\s*주\s*상\s*장\s*일)`)
)

func buildNewSharesLabel() event.FormLabel {
	return append(event.FormLabel{reUnderlyingShares}, event.NewFormLabel("전환가능 주식수", "발행할 주식수", "전환청구 주식수", "상장예정 주식수")...)
}

func (Parser) Family() event.Family { return event.FamilyMezzanine }

func classifyBond(compact string) (BondKind, bool) {
	switch {
	case strings.Contains(compact, "전환사채"):
		return BondCB, true
	case strings.Contains(compact, "신주인수권부사채"):
		return BondBW, true
	case strings.Contains(compact, "교환사채"):
		return BondEB, true
	default:
		return "", false
	}
}

func classifyEventKind(compact string) (EventKind, bool) {
	switch {
	case strings.Contains(compact, "가액의조정") || strings.Contains(compact, "가액조정") || strings.Contains(compact, "리픽싱"):
		return EventRefix, true
	case strings.Contains(compact, "전환청구") || strings.Contains(compact, "행사권행사"):
		return EventConvert, true
	case strings.Contains(compact, "만기전") || strings.Contains(compact, "소각"):
		return EventRetire, true
	case strings.Contains(compact, "매도결정"):
		return EventResale, true
	case strings.Contains(compact, "발행"):
		return EventIssue, true
	default:
		return "", false
	}
}

func classifyBondAndEvent(reportName string) (BondKind, EventKind, bool) {
	compact := event.StripInlineSpaces(reportName)
	bond, okBond := classifyBond(compact)
	kind, okKind := classifyEventKind(compact)
	return bond, kind, okBond && okKind
}

func (Parser) Matches(reportName string) bool {
	_, _, ok := classifyBondAndEvent(reportName)
	return ok && !event.IsAttachmentOnlyAmendment(reportName)
}

type bondTerms struct {
	principal       event.FormNumber
	conversionPrice event.FormNumber
	prevPrice       event.FormNumber
	newShares       event.FormNumber
}

func readBondTerms(kind EventKind, form string) bondTerms {
	terms := bondTerms{principal: principalLabel.ReadWon(form)}
	terms.newShares, _ = newSharesLabel.ReadShares(form)
	if kind == EventRefix {
		terms.prevPrice, terms.conversionPrice = readRefixPrices(form)
		return terms
	}
	terms.conversionPrice = conversionPriceLabel.ReadWon(form)
	return terms
}

func (b bondTerms) unread(kind EventKind) string {
	principal := event.FieldRead{Name: "principal", Read: b.principal.Read}
	conversionPrice := event.FieldRead{Name: "conversion_price", Read: b.conversionPrice.Read}
	newShares := event.FieldRead{Name: "new_shares", Read: b.newShares.Read}
	switch kind {
	case EventIssue:
		return event.UnreadFields(principal, conversionPrice, newShares)
	case EventRefix:
		return event.UnreadFields(event.FieldRead{Name: "prev_price", Read: b.prevPrice.Read}, conversionPrice)
	case EventResale:
		return event.UnreadFields(principal)
	case EventConvert:
		return event.UnreadFields(newShares)
	default:
		return ""
	}
}

func (Parser) Parse(in event.DisclosureInput) (event.ParsedDisclosure, error) {
	bond, kind, ok := classifyBondAndEvent(in.ReportName)
	if !ok {
		return event.ParsedDisclosure{}, fmt.Errorf("mezzanine: unsupported report_name %q", in.ReportName)
	}
	dt, err := timeline.ParseDate(in.RceptDt)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	form := event.MainForm(in.PlainText)
	terms := readBondTerms(kind, form)
	var listDt timeline.Date
	if tail := event.AnchorTail(form, reListingAnchor, 64); tail != "" {
		listDt = event.ParseFirstDate(tail)
	}
	isAmend := event.IsAmendmentTitle(in.ReportName)
	supersedes := ""
	if isAmend {
		supersedes = event.ExtractParentRceptNo(in.PlainText, in.RceptNo)
	}
	prevPx, convPx := terms.prevPrice.Value, terms.conversionPrice.Value
	doc := Doc{
		RceptNo:         in.RceptNo,
		RceptDate:       dt,
		StockCode:       in.StockCode,
		CorpName:        in.CorpName,
		ReportName:      in.ReportName,
		Bond:            bond,
		Kind:            kind,
		PrincipalKRW:    terms.principal.Value,
		ConversionPrice: convPx,
		PrevPrice:       prevPx,
		FloorPrice:      floorPriceLabel.ReadWon(form).Value,
		FloorRefixBps:   extractFloorBps(form),
		NewShares:       terms.newShares.Value,
		ListingDate:     listDt,
		IsUpwardRefix:   kind == EventRefix && prevPx > 0 && convPx > prevPx,
		IsAmendment:     isAmend,
	}
	return event.ParsedDisclosure{
		Family:     event.FamilyMezzanine,
		RceptNo:    in.RceptNo,
		Supersedes: supersedes,
		StockCode:  in.StockCode,
		ReportName: in.ReportName,
		EventDate:  dt,
		Unread:     terms.unread(kind),
		Detail:     doc,
	}, nil
}
