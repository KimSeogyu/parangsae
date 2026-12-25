package ownership

import (
	"fmt"
	"math"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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

func (Doc) DisclosureFamily() event.Family { return event.FamilyOwnership }

type Parser struct{}

var (
	reHolderAnchor    = event.LazyPattern(`(?:보\s*고\s*자|성\s*명\s*\(?명\s*칭\)?|대\s*표\s*보\s*고\s*자)\s*[:|]?\s*([^\n|]{1,40})`)
	rePrevRatio       = event.LazyPattern(`(?:직\s*전\s*보\s*고\s*비\s*율|직\s*전\s*소\s*유\s*비\s*율)`)
	reCurrRatio       = event.LazyPattern(`(?:이\s*번\s*보\s*고\s*비\s*율|변\s*동\s*후\s*비\s*율|보\s*유\s*비\s*율)`)
	reDeltaShares     = event.LazyPattern(`(?:증\s*감\s*주\s*식\s*수|변\s*동\s*주\s*식\s*수)`)
	reTxAction        = event.LazyPattern(`(장\s*내\s*매\s*수|장\s*내\s*매\s*도|증\s*여|상\s*속|장\s*외\s*매\s*수|장\s*외\s*매\s*도)`)
	reTxDate          = event.LazyPattern(event.YMDCapturePat + `|(?:19|20)[0-9]{2}\s*년|\b[0-9]{1,2}\s*월|\b[0-9]{1,2}\s*일`)
	reTxWonAmt        = event.LazyPattern(`(?:\(\s*[0-9][0-9,]*\s*\)|[△▲\-+]?\s*[0-9][0-9,]*)\s*(?:조\s*원|억\s*원|백\s*만\s*원|천\s*원|원)`)
	reTxShareExplicit = event.LazyPattern(`(\(\s*[0-9][0-9,]*\s*\)|(?:△|▲|\-|\+)?\s*[0-9][0-9,]*)\s*주`)
	reTxSharePlain    = event.LazyPattern(`(\(\s*[0-9][0-9,]*\s*\)|(?:△|▲|\-|\+)?\s*[0-9][0-9,]*)`)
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
	return ok && !event.IsAttachmentOnlyAmendment(reportName)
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

type txSharesSummary struct {
	delta        int64
	hasMarketBuy bool
}

func parseAnchorPctBps(plainText string, re *event.Pattern) fixed.Bps {
	tail := event.AnchorTail(plainText, re, 64)
	if tail == "" {
		return fixed.Bps{}
	}
	if sb, ok := event.ParsePctBps(tail); ok {
		if b, err := fixed.NewBps(sb.Int64()); err == nil {
			return b
		}
	}
	return fixed.Bps{}
}

type txLineResult struct {
	delta        int64
	hasMarketBuy bool
	matched      bool
}

func parseTxLine(line, rceptNo string) (txLineResult, error) {
	loc := reTxAction.FindStringIndex(line)
	if loc == nil {
		return txLineResult{}, nil
	}
	act := event.StripInlineSpaces(line[loc[0]:loc[1]])
	v, ok := parseTxLineShares(line[loc[1]:])
	if !ok {
		return txLineResult{matched: true}, nil
	}
	if (act == "장내매도" || act == "장외매도") && v > 0 {
		if v == math.MinInt64 {
			return txLineResult{}, fmt.Errorf("ownership %s: %w", rceptNo, fixed.ErrOverflow)
		}
		v = -v
	}
	return txLineResult{
		delta:        v,
		hasMarketBuy: act == "장내매수" && v > 0,
		matched:      true,
	}, nil
}

func parseTxShares(plainText, rceptNo, shareUnit string) (txSharesSummary, error) {
	var res txSharesSummary
	foundTxRows := false
	for _, line := range strings.Split(plainText, "\n") {
		lr, err := parseTxLine(line, rceptNo)
		if err != nil {
			return txSharesSummary{}, err
		}
		if !lr.matched {
			continue
		}
		foundTxRows = true
		res.hasMarketBuy = res.hasMarketBuy || lr.hasMarketBuy
		sum, addErr := fixed.CheckedAddInt64(res.delta, lr.delta)
		if addErr != nil {
			return txSharesSummary{}, fmt.Errorf("ownership %s: delta_shares overflow: %w", rceptNo, addErr)
		}
		res.delta = sum
	}
	if !foundTxRows {
		if tail := event.AnchorTail(plainText, reDeltaShares, 64); tail != "" {
			if v, ok := event.ParseShares(tail, shareUnit); ok {
				res.delta = v
			}
		}
	}
	return res, nil
}

func (Parser) Parse(in event.DisclosureInput) (event.ParsedDisclosure, error) {
	kind, ok := classifyReportKind(in.ReportName)
	if !ok {
		return event.ParsedDisclosure{}, fmt.Errorf("ownership: unsupported report_name %q", in.ReportName)
	}
	dt, err := timeline.ParseDate(in.RceptDt)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	shareUnit := event.DetectTableShareUnit(in.PlainText)
	var holder string
	if m := reHolderAnchor.FindStringSubmatch(in.PlainText); len(m) == 2 {
		holder = strings.TrimSpace(m[1])
	}
	prevBps := parseAnchorPctBps(in.PlainText, rePrevRatio)
	currBps := parseAnchorPctBps(in.PlainText, reCurrRatio)
	txSum, err := parseTxShares(in.PlainText, in.RceptNo, shareUnit)
	if err != nil {
		return event.ParsedDisclosure{}, err
	}
	purpose := PurposeUnknown
	if kind == KindMajor5 {
		purpose = detectPurpose(in.PlainText)
	}
	isAmend := event.IsAmendmentTitle(in.ReportName)
	supersedes := ""
	if isAmend {
		supersedes = event.ExtractParentRceptNo(in.PlainText, in.RceptNo)
	}
	doc := Doc{
		RceptNo:       in.RceptNo,
		RceptDate:     dt,
		StockCode:     in.StockCode,
		CorpName:      in.CorpName,
		ReportName:    in.ReportName,
		Kind:          kind,
		Purpose:       purpose,
		HolderName:    holder,
		PrevRatioBps:  prevBps,
		CurrRatioBps:  currBps,
		DeltaShares:   txSum.delta,
		IsOnMarketBuy: txSum.hasMarketBuy,
		IsAmendment:   isAmend,
	}
	return event.ParsedDisclosure{
		Family:     event.FamilyOwnership,
		RceptNo:    in.RceptNo,
		Supersedes: supersedes,
		StockCode:  in.StockCode,
		ReportName: in.ReportName,
		EventDate:  dt,
		Detail:     doc,
	}, nil
}
