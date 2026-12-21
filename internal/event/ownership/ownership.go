package ownership

import (
	"fmt"
	"math"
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
	reHolderAnchor    = regexp.MustCompile(`(?:보\s*고\s*자|성\s*명\s*\(?명\s*칭\)?|대\s*표\s*보\s*고\s*자)\s*[:|]?\s*([^\n|]{1,40})`)
	rePrevRatio       = regexp.MustCompile(`(?:직\s*전\s*보\s*고\s*비\s*율|직\s*전\s*소\s*유\s*비\s*율)`)
	reCurrRatio       = regexp.MustCompile(`(?:이\s*번\s*보\s*고\s*비\s*율|변\s*동\s*후\s*비\s*율|보\s*유\s*비\s*율)`)
	reDeltaShares     = regexp.MustCompile(`(?:증\s*감\s*주\s*식\s*수|변\s*동\s*주\s*식\s*수)`)
	reTxAction        = regexp.MustCompile(`(장\s*내\s*매\s*수|장\s*내\s*매\s*도|증\s*여|상\s*속|장\s*외\s*매\s*수|장\s*외\s*매\s*도)`)
	reTxDate          = regexp.MustCompile(event.YMDCapturePat + `|(?:19|20)[0-9]{2}\s*년|\b[0-9]{1,2}\s*월|\b[0-9]{1,2}\s*일`)
	reTxWonAmt        = regexp.MustCompile(`(?:\(\s*[0-9][0-9,]*\s*\)|[△▲\-+]?\s*[0-9][0-9,]*)\s*(?:조\s*원|억\s*원|백\s*만\s*원|천\s*원|원)`)
	reTxShareExplicit = regexp.MustCompile(`(\(\s*[0-9][0-9,]*\s*\)|(?:△|▲|\-|\+)?\s*[0-9][0-9,]*)\s*주`)
	reTxSharePlain    = regexp.MustCompile(`(\(\s*[0-9][0-9,]*\s*\)|(?:△|▲|\-|\+)?\s*[0-9][0-9,]*)`)
)

func parseTxLineShares(tail string) (int64, bool) {
	clean := reTxDate.ReplaceAllString(tail, " ")
	clean = reTxWonAmt.ReplaceAllString(clean, " ")
	if m := reTxShareExplicit.FindStringSubmatch(clean); len(m) == 2 {
		return event.ParseSignedInt(m[1])
	}
	if m := reTxSharePlain.FindStringSubmatch(clean); len(m) == 2 {
		return event.ParseSignedInt(m[1])
	}
	return 0, false
}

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
	foundTxRows := false
	for _, line := range strings.Split(plainText, "\n") {
		loc := reTxAction.FindStringIndex(line)
		if loc == nil {
			continue
		}
		foundTxRows = true
		act := event.StripInlineSpaces(line[loc[0]:loc[1]])
		v, ok := parseTxLineShares(line[loc[1]:])
		if !ok {
			continue
		}
		if (act == "장내매도" || act == "장외매도") && v > 0 {
			if v == math.MinInt64 {
				return event.ParsedDisclosure{}, fmt.Errorf("ownership %s: %w", rceptNo, fixed.ErrOverflow)
			}
			v = -v
		}
		if act == "장내매수" && v > 0 {
			hasMarketBuy = true
		}
		sum, addErr := fixed.CheckedAdd(deltaShares, v)
		if addErr != nil {
			return event.ParsedDisclosure{}, fmt.Errorf("ownership %s: delta_shares overflow: %w", rceptNo, addErr)
		}
		deltaShares = sum
	}
	if !foundTxRows {
		if tail := event.AnchorTail(plainText, reDeltaShares, 64); tail != "" {
			if v, ok := event.ParseShares(tail, shareUnit); ok {
				deltaShares = v
			}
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
