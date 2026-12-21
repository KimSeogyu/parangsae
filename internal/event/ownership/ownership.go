package ownership

import (
	"fmt"
	"regexp"
	"strings"

	"parangsae/internal/event"
	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

type ReportKind string

const (
	KindMajor5  ReportKind = "major5"
	KindInsider ReportKind = "insider"
)

type PurposeTier string

const (
	PurposeUnknown    PurposeTier = "unknown"
	PurposeSimple     PurposeTier = "simple"
	PurposeGeneral    PurposeTier = "general"
	PurposeManagement PurposeTier = "management"
)

type Doc struct {
	RceptNo       string
	RceptDate     timeline.Date
	StockCode     string
	CorpName      string
	ReportName    string
	Kind          ReportKind
	Purpose       PurposeTier
	HolderName    string
	PrevRatioBps  fixed.Bps
	CurrRatioBps  fixed.Bps
	DeltaShares   int64
	IsOnMarketBuy bool
	IsAmendment   bool
}

type Parser struct{}

var (
	reHolderAnchor = regexp.MustCompile(`(?:보\s*고\s*자|성\s*명\s*\(?명\s*칭\)?|대\s*표\s*보\s*고\s*자)\s*[:|]?\s*([^\n|]{1,40})`)
	rePrevRatio    = regexp.MustCompile(`(?:직\s*전\s*보\s*고\s*비\s*율|직\s*전\s*소\s*유\s*비\s*율)`)
	reCurrRatio    = regexp.MustCompile(`(?:이\s*번\s*보\s*고\s*비\s*율|변\s*동\s*후\s*비\s*율|보\s*유\s*비\s*율)`)
	reDeltaShares  = regexp.MustCompile(`(?:증\s*감\s*주\s*식\s*수|변\s*동\s*주\s*식\s*수)`)
	reTxRow        = regexp.MustCompile(`(장\s*내\s*매\s*수|장\s*내\s*매\s*도|증\s*여|상\s*속|장\s*외\s*매\s*수|장\s*외\s*매\s*도)[^\n]{0,40}?(\(|△|▲|\-|\+)?\s*([0-9][0-9,]*)\s*주?`)
)

func (Parser) Family() event.Family { return event.FamilyOwnership }

func classifyReportKind(reportName string) (ReportKind, bool) {
	c := event.StripInlineSpaces(reportName)
	switch {
	case strings.Contains(c, "대량보유"):
		return KindMajor5, true
	case strings.Contains(c, "임원") && strings.Contains(c, "소유상황"):
		return KindInsider, true
	case strings.Contains(c, "주요주주") && strings.Contains(c, "소유상황"):
		return KindInsider, true
	default:
		return "", false
	}
}

func (Parser) Matches(reportName string) bool {
	_, ok := classifyReportKind(reportName)
	return ok
}

func detectPurpose(plainText string) PurposeTier {
	c := event.StripInlineSpaces(plainText)
	switch {
	case strings.Contains(c, "경영권영향") || strings.Contains(c, "경영참여"):
		return PurposeManagement
	case strings.Contains(c, "일반투자"):
		return PurposeGeneral
	case strings.Contains(c, "단순투자"):
		return PurposeSimple
	default:
		return PurposeUnknown
	}
}

func (Parser) Parse(rceptNo, rceptDt, stockCode, corpName, reportName, plainText string) (event.ParsedDisclosure, error) {
	kind, ok := classifyReportKind(reportName)
	if !ok {
		return event.ParsedDisclosure{}, fmt.Errorf("ownership: unsupported report_name %q", reportName)
	}
	dt, err := timeline.ParseDate(rceptDt)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	shareUnit := event.DetectTableShareUnit(plainText)
	var holder string
	if m := reHolderAnchor.FindStringSubmatch(plainText); len(m) == 2 {
		holder = strings.TrimSpace(m[1])
	}
	var prevBps, currBps fixed.Bps
	if tail := event.AnchorTail(plainText, rePrevRatio, 64); tail != "" {
		if b, ok := event.ParsePctBps(tail); ok {
			prevBps = b
		}
	}
	if tail := event.AnchorTail(plainText, reCurrRatio, 64); tail != "" {
		if b, ok := event.ParsePctBps(tail); ok {
			currBps = b
		}
	}
	var deltaShares int64
	var hasMarketBuy bool
	if rows := reTxRow.FindAllStringSubmatch(plainText, -1); len(rows) > 0 {
		for _, r := range rows {
			act := event.StripInlineSpaces(r[1])
			v, ok := event.ParseSignedInt(r[2] + r[3])
			if !ok {
				continue
			}
			if (act == "장내매도" || act == "장외매도") && v > 0 {
				v = -v
			}
			if act == "장내매수" && v > 0 {
				hasMarketBuy = true
			}
			deltaShares += v
		}
	} else if tail := event.AnchorTail(plainText, reDeltaShares, 64); tail != "" {
		if v, ok := event.ParseShares(tail, shareUnit); ok {
			deltaShares = v
		}
	}
	purpose := PurposeUnknown
	if kind == KindMajor5 {
		purpose = detectPurpose(plainText)
	}
	isAmend := event.IsAmendmentTitle(reportName)
	supersedes := ""
	if isAmend {
		supersedes = event.ExtractParentRceptNo(plainText, rceptNo)
	}
	doc := Doc{
		RceptNo:       rceptNo,
		RceptDate:     dt,
		StockCode:     stockCode,
		CorpName:      corpName,
		ReportName:    reportName,
		Kind:          kind,
		Purpose:       purpose,
		HolderName:    holder,
		PrevRatioBps:  prevBps,
		CurrRatioBps:  currBps,
		DeltaShares:   deltaShares,
		IsOnMarketBuy: hasMarketBuy,
		IsAmendment:   isAmend,
	}
	return event.ParsedDisclosure{
		Family:      event.FamilyOwnership,
		RceptNo:     rceptNo,
		Supersedes:  supersedes,
		StockCode:   stockCode,
		ReportName:  reportName,
		EventDate:   dt,
		AvailableTs: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
		Detail:      doc,
	}, nil
}
