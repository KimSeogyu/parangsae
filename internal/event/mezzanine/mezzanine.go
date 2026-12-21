package mezzanine

import (
	"fmt"
	"regexp"
	"strings"

	"parangsae/internal/event"
	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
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
	FloorRefixBps   fixed.Bps
	NewShares       int64
	ListingDate     timeline.Date
	IsUpwardRefix   bool
	IsAmendment     bool
}

type Parser struct{}

var (
	rePrincipalAnchor  = regexp.MustCompile(`(?:권\s*면\s*(?:\(?전\s*자\s*등\s*록\s*\)?)?\s*총\s*액|사\s*채\s*권\s*면\s*총\s*액|발\s*행\s*총\s*액)`)
	reAfterPriceAnchor = regexp.MustCompile(`조\s*정\s*후\s*(?:전\s*환|행\s*사|교\s*환)\s*가\s*액`)
	reConvPriceAnchor  = regexp.MustCompile(`(?:전\s*환|행\s*사|교\s*환)\s*가\s*액`)
	rePrevPriceAnchor  = regexp.MustCompile(`조\s*정\s*전\s*(?:전\s*환|행\s*사|교\s*환)\s*가\s*액`)
	reFloorAnchor      = regexp.MustCompile(`(?:최\s*저\s*조\s*정\s*가\s*액\s*비\s*율|리\s*픽\s*싱\s*하\s*한|하\s*한\s*비\s*율)`)
	reNewSharesAnchor  = regexp.MustCompile(`(?:전\s*환\s*가\s*능\s*주\s*식\s*수|발\s*행\s*할\s*주\s*식\s*수|전\s*환\s*청\s*구\s*주\s*식\s*수|상\s*장\s*예\s*정\s*주\s*식\s*수)`)
	reListingAnchor    = regexp.MustCompile(`(?:상\s*장\s*예\s*정\s*일|신\s*주\s*상\s*장\s*일)`)
)

func (Parser) Family() event.Family { return event.FamilyMezzanine }

func classifyBondAndEvent(reportName string) (BondKind, EventKind, bool) {
	c := event.StripInlineSpaces(reportName)
	var bond BondKind
	switch {
	case strings.Contains(c, "전환사채"):
		bond = BondCB
	case strings.Contains(c, "신주인수권부사채"):
		bond = BondBW
	case strings.Contains(c, "교환사채"):
		bond = BondEB
	default:
		return "", "", false
	}
	var kind EventKind
	switch {
	case strings.Contains(c, "가액의조정") || strings.Contains(c, "가액조정") || strings.Contains(c, "리픽싱"):
		kind = EventRefix
	case strings.Contains(c, "전환청구") || strings.Contains(c, "행사권행사"):
		kind = EventConvert
	case strings.Contains(c, "만기전") || strings.Contains(c, "소각"):
		kind = EventRetire
	default:
		kind = EventIssue
	}
	return bond, kind, true
}

func (Parser) Matches(reportName string) bool {
	_, _, ok := classifyBondAndEvent(reportName)
	return ok
}

func (Parser) Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error) {
	bond, kind, ok := classifyBondAndEvent(reportName)
	if !ok {
		return event.ParsedDisclosure{}, fmt.Errorf("mezzanine: unsupported report_name %q", reportName)
	}
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	wonUnit := event.DetectTableWonUnit(plainText)
	shareUnit := event.DetectTableShareUnit(plainText)
	var principal, convPx, prevPx, newShares int64
	if tail := event.AnchorTail(plainText, rePrincipalAnchor, 96); tail != "" {
		if v, ok := event.ParseWonKRW(tail, wonUnit); ok && v > 0 {
			principal = v
		}
	}
	if tail := event.AnchorTail(plainText, rePrevPriceAnchor, 64); tail != "" {
		if v, ok := event.ParseWonKRW(tail, "원"); ok && v > 0 {
			prevPx = v
		}
	}
	if tail := event.AnchorTail(plainText, reAfterPriceAnchor, 64); tail != "" {
		if v, ok := event.ParseWonKRW(tail, "원"); ok && v > 0 {
			convPx = v
		}
	} else if tail := event.AnchorTail(plainText, reConvPriceAnchor, 64); tail != "" {
		if v, ok := event.ParseWonKRW(tail, "원"); ok && v > 0 {
			convPx = v
		}
	}
	var floorBps fixed.Bps
	if tail := event.AnchorTail(plainText, reFloorAnchor, 64); tail != "" {
		if b, ok := event.ParsePctBps(tail); ok && b.Int64() > 0 && b.Int64() <= fixed.BpsDenom {
			floorBps = b
		}
	}
	if tail := event.AnchorTail(plainText, reNewSharesAnchor, 96); tail != "" {
		if v, ok := event.ParseShares(tail, shareUnit); ok && v > 0 {
			newShares = v
		}
	}
	var listDt timeline.Date
	if tail := event.AnchorTail(plainText, reListingAnchor, 64); tail != "" {
		listDt = event.ParseFirstDate(tail)
	}
	isUpward := kind == EventRefix && prevPx > 0 && convPx > prevPx
	isAmend := event.IsAmendmentTitle(reportName)
	supersedes := ""
	if isAmend {
		supersedes = event.ExtractParentRceptNo(plainText, rceptNo)
	}
	doc := Doc{
		RceptNo:         rceptNo,
		RceptDate:       dt,
		StockCode:       stockCode,
		CorpName:        corpName,
		ReportName:      reportName,
		Bond:            bond,
		Kind:            kind,
		PrincipalKRW:    principal,
		ConversionPrice: convPx,
		PrevPrice:       prevPx,
		FloorRefixBps:   floorBps,
		NewShares:       newShares,
		ListingDate:     listDt,
		IsUpwardRefix:   isUpward,
		IsAmendment:     isAmend,
	}
	return event.ParsedDisclosure{
		Family:      event.FamilyMezzanine,
		RceptNo:     rceptNo,
		Supersedes:  supersedes,
		StockCode:   stockCode,
		ReportName:  reportName,
		EventDate:   dt,
		AvailableTs: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
		Detail:      doc,
	}, nil
}
