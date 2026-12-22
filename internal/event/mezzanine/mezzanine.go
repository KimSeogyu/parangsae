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
	reBeforeHeader     = regexp.MustCompile(`조\s*정\s*전`)
	reAfterHeader      = regexp.MustCompile(`조\s*정\s*후`)
)

func splitPipeCells(line string) []string {
	t := strings.TrimSpace(line)
	if len(t) >= 2 && strings.HasPrefix(t, "|") && strings.HasSuffix(t, "|") {
		t = t[1 : len(t)-1]
	}
	raw := strings.Split(t, "|")
	out := make([]string, len(raw))
	for i, c := range raw {
		out[i] = strings.TrimSpace(c)
	}
	return out
}

func isPipeSeparator(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" || !strings.Contains(t, "-") {
		return false
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		if c != '-' && c != '|' && c != ':' && c != ' ' && c != '\t' {
			return false
		}
	}
	return true
}

func findRefixCols(cells []string) (int, int) {
	beforeCol, afterCol := -1, -1
	for idx, c := range cells {
		if beforeCol < 0 && reBeforeHeader.MatchString(c) && !reAfterHeader.MatchString(c) {
			beforeCol = idx
		}
		if afterCol < 0 && reAfterHeader.MatchString(c) {
			afterCol = idx
		}
	}
	return beforeCol, afterCol
}

func isRefixPriceRow(row []string, beforeCol, afterCol int) bool {
	for ci := range row {
		if ci == beforeCol || ci == afterCol {
			continue
		}
		if reConvPriceAnchor.MatchString(row[ci]) {
			return true
		}
	}
	return false
}

func scanRefixTableRows(lines []string, startIdx, beforeCol, afterCol int) (int64, int64, bool) {
	for j := startIdx + 1; j < len(lines); j++ {
		trimmed := strings.TrimSpace(lines[j])
		if trimmed == "" || isPipeSeparator(trimmed) {
			continue
		}
		if !strings.Contains(trimmed, "|") {
			return 0, 0, false
		}
		row := splitPipeCells(trimmed)
		if len(row) <= beforeCol || len(row) <= afterCol || !isRefixPriceRow(row, beforeCol, afterCol) {
			continue
		}
		pBefore, okB := event.ParseWonKRW(row[beforeCol], "원")
		pAfter, okA := event.ParseWonKRW(row[afterCol], "원")
		if okB && okA && pBefore > 0 && pAfter > 0 {
			return pBefore, pAfter, true
		}
	}
	return 0, 0, false
}

func extractRefixTablePrices(plainText string) (int64, int64, bool) {
	lines := strings.Split(strings.ReplaceAll(plainText, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if !strings.Contains(line, "|") {
			continue
		}
		beforeCol, afterCol := findRefixCols(splitPipeCells(line))
		if beforeCol < 0 || afterCol < 0 {
			continue
		}
		if pBefore, pAfter, ok := scanRefixTableRows(lines, i, beforeCol, afterCol); ok {
			return pBefore, pAfter, true
		}
	}
	return 0, 0, false
}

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
	return ok && !event.IsAttachmentOnlyAmendment(reportName)
}

func parsePositiveAnchorWon(plainText string, re *regexp.Regexp, maxBytes int, unit string) int64 {
	tail := event.AnchorTail(plainText, re, maxBytes)
	if tail == "" {
		return 0
	}
	if v, ok := event.ParseWonKRW(tail, unit); ok && v > 0 {
		return v
	}
	return 0
}

func extractRefixPrices(plainText string) (int64, int64) {
	prevPx := parsePositiveAnchorWon(plainText, rePrevPriceAnchor, 64, "원")
	convPx := parsePositiveAnchorWon(plainText, reAfterPriceAnchor, 64, "원")
	if prevPx == 0 || convPx == 0 {
		if tbPrev, tbAfter, ok := extractRefixTablePrices(plainText); ok {
			if prevPx == 0 {
				prevPx = tbPrev
			}
			if convPx == 0 {
				convPx = tbAfter
			}
		}
	}
	if convPx == 0 {
		convPx = parsePositiveAnchorWon(plainText, reConvPriceAnchor, 64, "원")
	}
	return prevPx, convPx
}

func extractFloorBps(plainText string) fixed.Bps {
	tail := event.AnchorTail(plainText, reFloorAnchor, 64)
	if tail == "" {
		return fixed.Bps{}
	}
	if b, ok := event.ParsePctBps(tail); ok && b.Int64() > 0 && b.Int64() <= fixed.BpsDenom {
		return b
	}
	return fixed.Bps{}
}

func extractNewShares(plainText, shareUnit string) int64 {
	tail := event.AnchorTail(plainText, reNewSharesAnchor, 96)
	if tail == "" {
		return 0
	}
	if v, ok := event.ParseShares(tail, shareUnit); ok && v > 0 {
		return v
	}
	return 0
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
	wonUnit := event.DetectTableWonUnit(in.PlainText)
	shareUnit := event.DetectTableShareUnit(in.PlainText)
	principal := parsePositiveAnchorWon(in.PlainText, rePrincipalAnchor, 96, wonUnit)
	prevPx, convPx := extractRefixPrices(in.PlainText)
	floorBps := extractFloorBps(in.PlainText)
	newShares := extractNewShares(in.PlainText, shareUnit)
	var listDt timeline.Date
	if tail := event.AnchorTail(in.PlainText, reListingAnchor, 64); tail != "" {
		listDt = event.ParseFirstDate(tail)
	}
	isAmend := event.IsAmendmentTitle(in.ReportName)
	supersedes := ""
	if isAmend {
		supersedes = event.ExtractParentRceptNo(in.PlainText, in.RceptNo)
	}
	doc := Doc{
		RceptNo:         in.RceptNo,
		RceptDate:       dt,
		StockCode:       in.StockCode,
		CorpName:        in.CorpName,
		ReportName:      in.ReportName,
		Bond:            bond,
		Kind:            kind,
		PrincipalKRW:    principal,
		ConversionPrice: convPx,
		PrevPrice:       prevPx,
		FloorRefixBps:   floorBps,
		NewShares:       newShares,
		ListingDate:     listDt,
		IsUpwardRefix:   kind == EventRefix && prevPx > 0 && convPx > prevPx,
		IsAmendment:     isAmend,
	}
	return event.ParsedDisclosure{
		Family:      event.FamilyMezzanine,
		RceptNo:     in.RceptNo,
		Supersedes:  supersedes,
		StockCode:   in.StockCode,
		ReportName:  in.ReportName,
		EventDate:   dt,
		AvailableTs: timeline.NewAvailableTs(dt.KSTMarketCloseMicros()),
		Detail:      doc,
	}, nil
}
