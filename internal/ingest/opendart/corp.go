package opendart

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

type CorpEntry struct {
	CorpCode   string
	CorpName   string
	StockCode  string
	ModifyDate timeline.Date
}

type CorpActionKind uint8

const (
	ActionSplit CorpActionKind = iota + 1
	ActionRightsIssue
	ActionDelist
)

type CorpActionEvent struct {
	RceptNo       string
	RceptDate     timeline.Date
	CorpCode      string
	StockCode     string
	Kind          CorpActionKind
	EffectiveDate timeline.Date
	Num           int64
	Den           int64
	CashPerShare  fixed.Price
}

var (
	reDARTYMD        = regexp.MustCompile(`(\d{4})\s*(?:년|[-./])\s*(\d{1,2})\s*(?:월|[-./])\s*(\d{1,2})\s*일?`)
	reDARTCompactYMD = regexp.MustCompile(`(?:^|[^\d])(\d{8})(?:$|[^\d])`)
)

func ResolveMarketFromFiling(corpCls, rm string) (instrument.Market, bool) {
	if strings.Contains(rm, "넥") {
		return 0, false
	}
	if strings.Contains(rm, "유") {
		return instrument.MarketKRXKOSPI, true
	}
	if strings.Contains(rm, "코") {
		return instrument.MarketKRXKOSDAQ, true
	}
	switch strings.TrimSpace(corpCls) {
	case "Y":
		return instrument.MarketKRXKOSPI, true
	case "K":
		return instrument.MarketKRXKOSDAQ, true
	default:
		return 0, false
	}
}

type cappedReader struct {
	r    io.Reader
	rem  int64
	over bool
}

func (cr *cappedReader) Read(p []byte) (int, error) {
	if cr.over {
		return 0, ErrResponseTooLarge
	}
	if int64(len(p)) > cr.rem+1 {
		p = p[:cr.rem+1]
	}
	n, err := cr.r.Read(p)
	cr.rem -= int64(n)
	if cr.rem < 0 {
		cr.over = true
		return 0, ErrResponseTooLarge
	}
	return n, err
}

func parseCorpCodesZipBytes(rawZip []byte) (map[string]CorpEntry, error) {
	zr, err := zip.NewReader(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		return nil, err
	}
	if len(zr.File) == 0 {
		return nil, fmt.Errorf("opendart: empty corpCode zip")
	}
	var target *zip.File
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if target == nil || strings.HasSuffix(strings.ToLower(f.Name), ".xml") {
			target = f
			if strings.HasSuffix(strings.ToLower(f.Name), ".xml") {
				break
			}
		}
	}
	if target == nil {
		return nil, fmt.Errorf("opendart: no xml entry in corpCode zip")
	}
	if target.UncompressedSize64 > uint64(MaxZipUncompressedBytes) {
		return nil, fmt.Errorf("%w: corpCode xml header %d > %d", ErrResponseTooLarge, target.UncompressedSize64, MaxZipUncompressedBytes)
	}
	rc, err := target.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	cr := &cappedReader{r: rc, rem: MaxZipUncompressedBytes}
	dec := xml.NewDecoder(cr)
	out := make(map[string]CorpEntry)
	type xmlItem struct {
		CorpCode   string `xml:"corp_code"`
		CorpName   string `xml:"corp_name"`
		StockCode  string `xml:"stock_code"`
		ModifyDate string `xml:"modify_date"`
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if cr.over {
				return nil, ErrResponseTooLarge
			}
			if errors.Is(err, zip.ErrFormat) {
				return nil, fmt.Errorf("%w: %w", ErrResponseTooLarge, err)
			}
			return nil, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "list" {
			continue
		}
		var item xmlItem
		if err := dec.DecodeElement(&item, &se); err != nil {
			if cr.over {
				return nil, ErrResponseTooLarge
			}
			if errors.Is(err, zip.ErrFormat) {
				return nil, fmt.Errorf("%w: %w", ErrResponseTooLarge, err)
			}
			return nil, err
		}
		stockCode := strings.TrimSpace(item.StockCode)
		if stockCode == "" {
			continue
		}
		if err := ValidateKRXSymbol(stockCode); err != nil {
			continue
		}
		corpCode := strings.TrimSpace(item.CorpCode)
		if err := ValidateCorpCode(corpCode); err != nil {
			return nil, err
		}
		var modDate timeline.Date
		modStr := strings.TrimSpace(item.ModifyDate)
		if modStr != "" {
			dt, err := timeline.ParseDate(modStr)
			if err != nil {
				return nil, err
			}
			modDate = dt
		}
		entry := CorpEntry{
			CorpCode:   corpCode,
			CorpName:   strings.TrimSpace(item.CorpName),
			StockCode:  stockCode,
			ModifyDate: modDate,
		}
		if prev, exists := out[stockCode]; !exists ||
			entry.ModifyDate.After(prev.ModifyDate) ||
			(entry.ModifyDate == prev.ModifyDate && entry.CorpCode > prev.CorpCode) {
			out[stockCode] = entry
		}
	}
	return out, nil
}

func (c *Client) FetchCorpCodesCached(ctx context.Context, cacheDir string) (map[string]CorpEntry, error) {
	var dst string
	if cacheDir != "" {
		dst = filepath.Join(cacheDir, "corpCode.zip")
		if info, err := os.Stat(dst); err == nil && info.Mode().IsRegular() && info.Size() <= MaxZipDownloadBytes {
			if time.Since(info.ModTime()) < 24*time.Hour {
				if b, err := os.ReadFile(dst); err == nil && IsValidZipBytes(b) {
					if entries, err := parseCorpCodesZipBytes(b); err == nil {
						return entries, nil
					}
				}
			}
		}
	}
	q := url.Values{}
	q.Set("crtfc_key", c.key)
	statusCode, body, err := c.getBounded(ctx, "/api/corpCode.xml", q, MaxZipDownloadBytes)
	if err != nil {
		return nil, err
	}
	if statusCode != http.StatusOK || !IsValidZipBytes(body) {
		return nil, c.scrub(fmt.Errorf("opendart corpCode invalid zip (status=%d len=%d)", statusCode, len(body)))
	}
	entries, err := parseCorpCodesZipBytes(body)
	if err != nil {
		return nil, c.scrub(err)
	}
	if dst != "" {
		if err := forward.WriteFileAtomic(dst, body, 0o600); err != nil {
			return nil, c.scrub(err)
		}
	}
	return entries, nil
}

func parseOpenDARTDate(raw string) (timeline.Date, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" {
		return timeline.Date{}, false
	}
	if dt, err := timeline.ParseDate(s); err == nil {
		return dt, true
	}
	m := reDARTYMD.FindStringSubmatch(s)
	if len(m) != 4 {
		return timeline.Date{}, false
	}
	y, err1 := strconv.Atoi(m[1])
	mo, err2 := strconv.Atoi(m[2])
	d, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil || mo < 1 || mo > 12 || d < 1 || d > 31 {
		return timeline.Date{}, false
	}
	dt := timeline.MakeDate(y, time.Month(mo), d)
	if dt.Year() != y || int(dt.Month()) != mo || dt.Day() != d {
		return timeline.Date{}, false
	}
	return dt, true
}

func parseOpenDARTInt(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" {
		return 0, false
	}
	cleaned := strings.ReplaceAll(s, ",", "")
	if cleaned == "" {
		return 0, false
	}
	for i := 0; i < len(cleaned); i++ {
		if cleaned[i] < '0' || cleaned[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(cleaned, 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

func isExplicitZeroNumeric(raw string) bool {
	s := strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	if s == "" || s == "-" {
		return false
	}
	hasZero := false
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			continue
		}
		if s[i] != '0' {
			return false
		}
		hasZero = true
	}
	return hasZero
}

func parseOpenDARTRatioTicks(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" {
		return 0, false
	}
	s = strings.ReplaceAll(s, ",", "")
	if dot := strings.IndexByte(s, '.'); dot >= 0 && len(s)-(dot+1) > 8 {
		s = s[:dot+1+8]
	}
	ticks, err := fixed.ParseDecimal(s)
	if err != nil || ticks <= 0 {
		return 0, false
	}
	return ticks, true
}

func parseRceptDate(rceptNo, rceptDt string) (timeline.Date, error) {
	if err := ValidateRceptNo(rceptNo); err != nil {
		return timeline.Date{}, err
	}
	if dt, ok := parseOpenDARTDate(rceptDt); ok {
		return dt, nil
	}
	return timeline.ParseDate(rceptNo[:8])
}

type corpActionSource uint8

const (
	sourceFric corpActionSource = iota + 1
	sourceCr
	sourcePiic
	sourceSplitDoc
)

type dartCorpActionCandidate struct {
	source    corpActionSource
	bddd      timeline.Date
	hasBddd   bool
	preShares int64
	isAmend   bool
	withdrawn bool
	event     CorpActionEvent
}

func preSharesCompatible(a, b int64) bool {
	return a == 0 || b == 0 || a == b
}

func candidateSupersedesPrev(c, prev dartCorpActionCandidate) bool {
	if c.source != prev.source || c.event.Kind != prev.event.Kind {
		return false
	}
	if c.hasBddd && prev.hasBddd && c.bddd == prev.bddd {
		return true
	}
	if !c.event.EffectiveDate.IsZero() && !prev.event.EffectiveDate.IsZero() && c.event.EffectiveDate == prev.event.EffectiveDate {
		return true
	}
	distinctBddd := c.hasBddd && prev.hasBddd
	if prev.withdrawn {
		return false
	}
	if c.withdrawn {
		if distinctBddd {
			return false
		}
		if c.isAmend && c.event.RceptDate.DaysSince(prev.event.RceptDate) <= 365 && preSharesCompatible(c.preShares, prev.preShares) {
			return true
		}
		if !prev.event.EffectiveDate.IsZero() && !c.event.RceptDate.After(prev.event.EffectiveDate) && preSharesCompatible(c.preShares, prev.preShares) {
			return true
		}
		if !prev.event.EffectiveDate.IsZero() && c.preShares > 0 && c.preShares == prev.preShares && c.event.RceptDate.DaysSince(prev.event.EffectiveDate) <= 90 {
			return true
		}
		return false
	}
	if c.isAmend && !distinctBddd && c.event.RceptDate.DaysSince(prev.event.RceptDate) <= 365 && preSharesCompatible(c.preShares, prev.preShares) {
		return true
	}
	if !prev.event.EffectiveDate.IsZero() && c.event.RceptDate.Before(prev.event.EffectiveDate) &&
		(!c.hasBddd || c.bddd.Before(prev.event.EffectiveDate)) &&
		preSharesCompatible(c.preShares, prev.preShares) &&
		(!distinctBddd || (c.isAmend && !c.withdrawn)) {
		return true
	}
	return false
}

func dedupCorpActionCandidates(cands []dartCorpActionCandidate) []CorpActionEvent {
	work := append([]dartCorpActionCandidate(nil), cands...)
	sort.SliceStable(work, func(i, j int) bool {
		if work[i].event.RceptDate.Int() != work[j].event.RceptDate.Int() {
			return work[i].event.RceptDate.Int() < work[j].event.RceptDate.Int()
		}
		return work[i].event.RceptNo < work[j].event.RceptNo
	})

	slots := make([]dartCorpActionCandidate, 0, len(work))
	for _, c := range work {
		matchedIdx := -1
		for i := len(slots) - 1; i >= 0; i-- {
			if candidateSupersedesPrev(c, slots[i]) {
				matchedIdx = i
				break
			}
		}
		if matchedIdx >= 0 {
			slots[matchedIdx] = c
		} else {
			slots = append(slots, c)
		}
	}

	type effKey struct {
		kind CorpActionKind
		date int
	}
	byEff := make(map[effKey]CorpActionEvent, len(slots))
	for _, s := range slots {
		if s.withdrawn || s.event.EffectiveDate.IsZero() {
			continue
		}
		ev := s.event
		k := effKey{kind: ev.Kind, date: ev.EffectiveDate.Int()}
		prev, exists := byEff[k]
		if !exists || ev.RceptNo > prev.RceptNo {
			byEff[k] = ev
		}
	}
	out := make([]CorpActionEvent, 0, len(byEff))
	for _, ev := range byEff {
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EffectiveDate.Int() != out[j].EffectiveDate.Int() {
			return out[i].EffectiveDate.Int() < out[j].EffectiveDate.Int()
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].RceptNo < out[j].RceptNo
	})
	return out
}

func MatchesStockSplitTitle(reportNm string) bool {
	compact := stripInlineSpaces(reportNm)
	return strings.Contains(compact, "주식분할결정") || strings.Contains(compact, "주식병합결정")
}

func findCompactSubstringBounds(s, compactTarget string) (int, int, bool) {
	if compactTarget == "" {
		return 0, 0, false
	}
	targetRunes := []rune(compactTarget)
	type runeSpan struct {
		r     rune
		start int
		end   int
	}
	spans := make([]runeSpan, 0, len(s))
	for idx, r := range s {
		if r == ' ' || r == '\t' || r == '\r' || r == '\u00a0' || r == '\u3000' {
			continue
		}
		spans = append(spans, runeSpan{r: r, start: idx, end: idx + len(string(r))})
	}
	if len(spans) < len(targetRunes) {
		return 0, 0, false
	}
	for i := 0; i+len(targetRunes) <= len(spans); i++ {
		ok := true
		for j, tr := range targetRunes {
			if spans[i+j].r != tr {
				ok = false
				break
			}
		}
		if ok {
			return spans[i].start, spans[i+len(targetRunes)-1].end, true
		}
	}
	return 0, 0, false
}

func extractFirstDateInText(s string) (timeline.Date, bool) {
	if m := reDARTYMD.FindString(s); m != "" {
		if dt, ok := parseOpenDARTDate(m); ok {
			return dt, true
		}
	}
	if sub := reDARTCompactYMD.FindStringSubmatch(s); len(sub) == 2 {
		if dt, err := timeline.ParseDate(sub[1]); err == nil && dt.Year() >= 1990 && dt.Year() <= 2100 {
			return dt, true
		}
	}
	return timeline.Date{}, false
}

func isExplicitUndeterminedValue(s string) bool {
	trimmed := strings.TrimLeft(s, " \t:：")
	if trimmed == "-" || strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "-\t") ||
		strings.HasPrefix(trimmed, "미정") || strings.HasPrefix(trimmed, "해당없음") {
		return true
	}
	return false
}

func hasOtherScheduleLabel(line string) bool {
	compact := stripInlineSpaces(line)
	for _, other := range []string{
		"주주총회",
		"구주권",
		"신주권교부",
		"이사회",
		"채권자",
		"명의개서",
	} {
		if strings.Contains(compact, other) {
			return true
		}
	}
	return false
}

func extractDateAfterLabels(plainText string, compactLabels []string) (timeline.Date, bool) {
	lines := strings.Split(plainText, "\n")
	for _, label := range compactLabels {
		for idx, line := range lines {
			_, endPos, found := findCompactSubstringBounds(line, label)
			if !found {
				continue
			}
			rest := line[endPos:]
			if isExplicitUndeterminedValue(rest) {
				break
			}
			if dt, ok := extractFirstDateInText(rest); ok {
				return dt, true
			}
			if idx+1 < len(lines) {
				nextLine := strings.TrimSpace(lines[idx+1])
				if isExplicitUndeterminedValue(nextLine) || hasOtherScheduleLabel(nextLine) {
					break
				}
				if dt, ok := extractFirstDateInText(nextLine); ok {
					return dt, true
				}
			}
		}
	}
	return timeline.Date{}, false
}

func extractStockSplitEffectiveDate(plainText string) (timeline.Date, bool) {
	if dt, ok := extractDateAfterLabels(plainText, []string{"신주권상장예정일", "신주의상장예정일", "변경상장예정일"}); ok {
		return dt, true
	}
	if dt, ok := extractDateAfterLabels(plainText, []string{"매매거래정지예정기간", "매매거래정지기간", "매매거래정지일"}); ok {
		return dt, true
	}
	if dt, ok := extractDateAfterLabels(plainText, []string{"신주권효력발생일", "효력발생일", "분할기준일", "병합기준일"}); ok {
		return dt, true
	}
	return timeline.Date{}, false
}

func hasActualWithdrawalStatement(plainText string) bool {
	hypotheticalPrefixes := []string{
		"될수",
		"할수",
		"가능",
		"시",
		"하는경우",
		"될경우",
		"여부",
	}
	searchFrom := 0
	for searchFrom < len(plainText) {
		rel := strings.Index(plainText[searchFrom:], "철회")
		if rel < 0 {
			break
		}
		afterIdx := searchFrom + rel + len("철회")
		searchFrom = afterIdx
		tail := plainText[afterIdx:]
		tailRunes := []rune(tail)
		if len(tailRunes) > 16 {
			tail = string(tailRunes[:16])
		}
		compactTail := stripInlineSpaces(tail)
		hypothetical := false
		for _, hp := range hypotheticalPrefixes {
			if strings.HasPrefix(compactTail, hp) {
				hypothetical = true
				break
			}
		}
		if !hypothetical {
			return true
		}
	}
	return false
}

func cutBeforeAnyCompact(s string, stops []string) string {
	best := len(s)
	for _, stop := range stops {
		if start, _, ok := findCompactSubstringBounds(s, stop); ok && start < best {
			best = start
		}
	}
	return s[:best]
}

func parseNumberAfterLabelSlice(s string) (int64, bool, bool) {
	trimmed := strings.TrimLeft(s, " \t:：")
	for {
		if strings.HasPrefix(trimmed, "(주)") {
			trimmed = strings.TrimLeft(strings.TrimPrefix(trimmed, "(주)"), " \t:：")
			continue
		}
		if strings.HasPrefix(trimmed, "(원)") {
			trimmed = strings.TrimLeft(strings.TrimPrefix(trimmed, "(원)"), " \t:：")
			continue
		}
		break
	}
	if trimmed == "" {
		return 0, false, false
	}
	if trimmed[0] == '-' && (len(trimmed) == 1 || trimmed[1] < '0' || trimmed[1] > '9') {
		return 0, true, true
	}
	limitRunes := []rune(trimmed)
	if len(limitRunes) > 40 {
		trimmed = string(limitRunes[:40])
	}
	trimmed = cutBeforeAnyCompact(trimmed, []string{"분할전", "분할후", "병합전", "병합후", "기타주식", "종류주식", "발행주식총수"})
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			continue
		}
		j := i
		for j < len(trimmed) && ((trimmed[j] >= '0' && trimmed[j] <= '9') || trimmed[j] == ',') {
			j++
		}
		tok := strings.ReplaceAll(trimmed[i:j], ",", "")
		if tok == "" {
			continue
		}
		allZero := true
		for k := 0; k < len(tok); k++ {
			if tok[k] != '0' {
				allZero = false
				break
			}
		}
		if allZero {
			return 0, true, true
		}
		v, err := strconv.ParseInt(tok, 10, 64)
		if err == nil && v > 0 {
			return v, false, true
		}
		i = j - 1
	}
	return 0, false, false
}

func parseTwoPositiveIntsOnFirstLine(s string) (int64, int64, bool) {
	line := s
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = line[:nl]
	}
	var nums [2]int64
	count := 0
	for i := 0; i < len(line) && count < 2; i++ {
		if line[i] < '0' || line[i] > '9' {
			continue
		}
		j := i
		for j < len(line) && ((line[j] >= '0' && line[j] <= '9') || line[j] == ',') {
			j++
		}
		tok := strings.ReplaceAll(line[i:j], ",", "")
		if v, err := strconv.ParseInt(tok, 10, 64); err == nil && v > 0 {
			nums[count] = v
			count++
		}
		i = j - 1
	}
	if count == 2 {
		return nums[0], nums[1], true
	}
	return 0, 0, false
}

func extractBeforeAfterFromSection(section string, rowSubLabel string) (int64, int64, bool) {
	var beforeVal, afterVal int64
	var beforeZero, afterZero, hasBefore, hasAfter bool
	for _, bfLabel := range []string{"분할전", "병합전"} {
		if _, endPos, ok := findCompactSubstringBounds(section, bfLabel); ok {
			beforeVal, beforeZero, hasBefore = parseNumberAfterLabelSlice(section[endPos:])
			if hasBefore {
				break
			}
		}
	}
	for _, afLabel := range []string{"분할후", "병합후"} {
		if _, endPos, ok := findCompactSubstringBounds(section, afLabel); ok {
			afterVal, afterZero, hasAfter = parseNumberAfterLabelSlice(section[endPos:])
			if hasAfter {
				break
			}
		}
	}
	if hasBefore && hasAfter {
		if beforeZero || afterZero || beforeVal == afterVal {
			return 0, 0, true
		}
		return beforeVal, afterVal, false
	}
	rowSlice := section
	if rowSubLabel != "" {
		if _, endPos, ok := findCompactSubstringBounds(section, rowSubLabel); ok {
			rowSlice = section[endPos:]
		}
	}
	if n1, n2, ok := parseTwoPositiveIntsOnFirstLine(rowSlice); ok {
		if n1 == n2 {
			return 0, 0, true
		}
		return n1, n2, false
	}
	return 0, 0, false
}

func hasBeforeLabelAt(s string, limit int) bool {
	for _, label := range []string{"분할전", "병합전"} {
		if start, _, ok := findCompactSubstringBounds(s, label); ok && start < limit {
			return true
		}
	}
	return false
}

func extractSplitShareCounts(plainText string) (int64, int64, bool) {
	_, endPos, ok := findCompactSubstringBounds(plainText, "발행주식총수")
	if !ok {
		return 0, 0, false
	}
	sub := plainText[endPos:]
	if len(sub) > 1200 {
		sub = string([]rune(sub)[:400])
	}
	sub = cutBeforeAnyCompact(sub, []string{"분할일정", "병합일정", "신주권상장", "매매거래정지"})
	if commonStart, commonEnd, hasCommon := findCompactSubstringBounds(sub, "보통주식"); hasCommon && !hasBeforeLabelAt(sub, commonStart) {
		sub = sub[commonEnd:]
	}
	sub = cutBeforeAnyCompact(sub, []string{"기타주식", "종류주식", "우선주식", "우선주"})
	return extractBeforeAfterFromSection(sub, "")
}

func extractSplitParValues(plainText string) (int64, int64, bool) {
	for _, label := range []string{"1주당가액", "1주당금액", "액면가액"} {
		_, endPos, ok := findCompactSubstringBounds(plainText, label)
		if !ok {
			continue
		}
		sub := plainText[endPos:]
		if len(sub) > 900 {
			sub = string([]rune(sub)[:300])
		}
		sub = cutBeforeAnyCompact(sub, []string{"발행주식총수", "기타주식", "종류주식", "분할일정", "병합일정"})
		return extractBeforeAfterFromSection(sub, "")
	}
	return 0, 0, false
}

func splitPipeCells(line string) []string {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) >= 2 && strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") {
		trimmed = trimmed[1 : len(trimmed)-1]
	}
	cells := strings.Split(trimmed, "|")
	for i, c := range cells {
		cells[i] = strings.TrimSpace(c)
	}
	return cells
}

func isAmendmentReportTitle(reportNm string) bool {
	compact := stripInlineSpaces(reportNm)
	return strings.Contains(compact, "기재정정") ||
		strings.Contains(compact, "정정신고서") ||
		strings.Contains(compact, "정정")
}

func projectSpaceAmendmentRow(line string, beforeFirst bool) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", false
	}
	var dateSpans [][2]int
	for _, match := range reDARTYMD.FindAllStringIndex(trimmed, -1) {
		dateSpans = append(dateSpans, [2]int{match[0], match[1]})
	}
	if len(dateSpans) == 0 {
		for _, match := range reDARTCompactYMD.FindAllStringSubmatchIndex(trimmed, -1) {
			if len(match) >= 4 && match[2] >= 0 {
				dateSpans = append(dateSpans, [2]int{match[2], match[3]})
			}
		}
	}
	if len(dateSpans) >= 2 {
		label := strings.TrimSpace(trimmed[:dateSpans[0][0]])
		afterSpan := dateSpans[1]
		if !beforeFirst {
			afterSpan = dateSpans[0]
		}
		if label != "" {
			return label + " : " + strings.TrimSpace(trimmed[afterSpan[0]:afterSpan[1]]), true
		}
	}
	return "", false
}

func projectSplitAmendmentTable(plainText string) string {
	lines := strings.Split(plainText, "\n")
	limit := len(lines)
	if limit > 80 {
		limit = 80
	}
	for hdrIdx := 0; hdrIdx < limit; hdrIdx++ {
		if strings.Contains(lines[hdrIdx], "|") {
			beforeCol, afterCol := -1, -1
			cells := splitPipeCells(lines[hdrIdx])
			for idx, c := range cells {
				compact := stripInlineSpaces(c)
				if beforeCol < 0 && strings.Contains(compact, "정정전") {
					beforeCol = idx
				}
				if afterCol < 0 && strings.Contains(compact, "정정후") {
					afterCol = idx
				}
			}
			if beforeCol < 0 || afterCol < 0 {
				continue
			}
			labelCols := beforeCol
			if afterCol < labelCols {
				labelCols = afterCol
			}
			out := append([]string(nil), lines[:hdrIdx]...)
			next := hdrIdx + 1
			for ; next < len(lines); next++ {
				if !strings.Contains(lines[next], "|") {
					break
				}
				row := splitPipeCells(lines[next])
				if len(row) <= afterCol {
					break
				}
				var label []string
				for _, c := range row[:labelCols] {
					if c != "" {
						label = append(label, c)
					}
				}
				out = append(out, strings.Join(label, " ")+" : "+row[afterCol])
			}
			return strings.Join(append(out, lines[next:]...), "\n")
		}
		compactHdr := stripInlineSpaces(lines[hdrIdx])
		beforePos := strings.Index(compactHdr, "정정전")
		afterPos := strings.Index(compactHdr, "정정후")
		if beforePos < 0 || afterPos < 0 {
			continue
		}
		beforeFirst := beforePos < afterPos
		out := append([]string(nil), lines[:hdrIdx]...)
		projectedAny := false
		next := hdrIdx + 1
		scanEnd := next + 30
		if scanEnd > len(lines) {
			scanEnd = len(lines)
		}
		for ; next < scanEnd; next++ {
			if isSplitAmendmentTableStopLine(lines[next]) {
				break
			}
			if proj, ok := projectSpaceAmendmentRow(lines[next], beforeFirst); ok {
				out = append(out, proj)
				projectedAny = true
			}
		}
		if projectedAny {
			return strings.Join(append(out, lines[next:]...), "\n")
		}
	}
	return plainText
}

func isSplitAmendmentTableStopLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.Contains(trimmed, "|") {
		return true
	}
	if len(trimmed) >= 2 && trimmed[0] >= '0' && trimmed[0] <= '9' {
		if trimmed[1] == '.' {
			return true
		}
		if len(trimmed) >= 3 && trimmed[1] >= '0' && trimmed[1] <= '9' && trimmed[2] == '.' {
			return true
		}
	}
	for _, pfx := range []string{"I.", "II.", "III.", "IV.", "V.", "주식분할 내용", "주식병합 내용", "발행주식총수", "분할일정", "병합일정"} {
		if strings.HasPrefix(trimmed, pfx) {
			return true
		}
	}
	return false
}

func parseStockSplitCandidate(rceptNo string, rceptDate timeline.Date, corpCode, stockCode, reportNm, plainText string) (dartCorpActionCandidate, bool) {
	if !MatchesStockSplitTitle(reportNm) {
		return dartCorpActionCandidate{}, false
	}
	plainText = projectSplitAmendmentTable(plainText)
	rceptNo = strings.TrimSpace(rceptNo)
	if rceptDate.IsZero() {
		if dt, err := parseRceptDate(rceptNo, ""); err == nil {
			rceptDate = dt
		}
	}
	compactNm := stripInlineSpaces(reportNm)
	isMerge := strings.Contains(compactNm, "주식병합결정")
	isAmend := strings.Contains(compactNm, "기재정정") ||
		strings.Contains(compactNm, "정정신고서") ||
		strings.Contains(compactNm, "정정")
	bddd, hasBddd := extractDateAfterLabels(plainText, []string{"이사회결의일"})
	effDate, hasEff := extractStockSplitEffectiveDate(plainText)

	titleWithdrawn := strings.Contains(compactNm, "철회") || strings.Contains(compactNm, "취소")
	bodyWithdrawn := hasActualWithdrawalStatement(plainText)
	beforeShares, afterShares, equalOrZeroShares := extractSplitShareCounts(plainText)
	beforePar, afterPar, equalOrZeroPar := extractSplitParValues(plainText)

	if titleWithdrawn || bodyWithdrawn || equalOrZeroShares || (beforeShares == 0 && equalOrZeroPar) {
		return dartCorpActionCandidate{
			source:    sourceSplitDoc,
			bddd:      bddd,
			hasBddd:   hasBddd,
			preShares: beforeShares,
			isAmend:   isAmend,
			withdrawn: true,
			event: CorpActionEvent{
				RceptNo:       rceptNo,
				RceptDate:     rceptDate,
				CorpCode:      corpCode,
				StockCode:     stockCode,
				Kind:          ActionSplit,
				EffectiveDate: effDate,
			},
		}, true
	}

	var num, den int64
	if beforeShares > 0 && afterShares > 0 && beforeShares != afterShares {
		den = beforeShares
		num = afterShares
	} else if beforePar > 0 && afterPar > 0 && beforePar != afterPar {
		num = beforePar
		den = afterPar
	} else {
		return dartCorpActionCandidate{}, false
	}

	if (!isMerge && num <= den) || (isMerge && num >= den) {
		return dartCorpActionCandidate{}, false
	}
	if !hasEff || effDate.IsZero() {
		return dartCorpActionCandidate{}, false
	}

	return dartCorpActionCandidate{
		source:    sourceSplitDoc,
		bddd:      bddd,
		hasBddd:   hasBddd,
		preShares: beforeShares,
		isAmend:   isAmend,
		withdrawn: false,
		event: CorpActionEvent{
			RceptNo:       rceptNo,
			RceptDate:     rceptDate,
			CorpCode:      corpCode,
			StockCode:     stockCode,
			Kind:          ActionSplit,
			EffectiveDate: effDate,
			Num:           num,
			Den:           den,
		},
	}, true
}

func ParseStockSplitDoc(rceptNo string, rceptDate timeline.Date, corpCode, stockCode, reportNm, plainText string) (CorpActionEvent, bool) {
	cand, ok := parseStockSplitCandidate(rceptNo, rceptDate, corpCode, stockCode, reportNm, plainText)
	if !ok || cand.withdrawn {
		return CorpActionEvent{}, false
	}
	return cand.event, true
}

func (c *Client) fetchDS005Raw(ctx context.Context, endpoint, corpCode, bgnDe, endDe string) ([]byte, bool, error) {
	q := url.Values{}
	q.Set("crtfc_key", c.key)
	q.Set("corp_code", corpCode)
	q.Set("bgn_de", bgnDe)
	q.Set("end_de", endDe)
	statusCode, body, err := c.getBounded(ctx, endpoint, q, MaxJSONResponseBytes)
	if err != nil {
		return nil, false, err
	}
	if statusCode != http.StatusOK {
		return nil, false, c.scrub(fmt.Errorf("opendart %s status=%d", endpoint, statusCode))
	}
	var env struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, false, c.scrub(err)
	}
	if env.Status == "013" {
		return nil, true, nil
	}
	if env.Status != "" && env.Status != "000" {
		return nil, false, c.scrub(fmt.Errorf("opendart %s: status=%s message=%s", endpoint, env.Status, env.Message))
	}
	return body, false, nil
}

func (c *Client) fetchCorpMajorIssueList(ctx context.Context, corpCode, bgnDe, endDe string) ([]ListItem, error) {
	all := make([]ListItem, 0)
	seenRcept := make(map[string]bool)
	for page := 1; ; page++ {
		q := url.Values{}
		q.Set("crtfc_key", c.key)
		q.Set("corp_code", corpCode)
		q.Set("bgn_de", bgnDe)
		q.Set("end_de", endDe)
		q.Set("pblntf_ty", "B")
		q.Set("last_reprt_at", "N")
		q.Set("page_no", fmt.Sprintf("%d", page))
		q.Set("page_count", "100")
		statusCode, body, err := c.getBounded(ctx, "/api/list.json", q, MaxJSONResponseBytes)
		if err != nil {
			return nil, err
		}
		if statusCode != http.StatusOK {
			return nil, c.scrub(fmt.Errorf("opendart list status=%d", statusCode))
		}
		var out ListResp
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, c.scrub(err)
		}
		if out.Status == "013" {
			break
		}
		if out.Status != "" && out.Status != "000" {
			return nil, c.scrub(fmt.Errorf("opendart: status=%s message=%s", out.Status, out.Message))
		}
		if len(out.List) == 0 {
			break
		}
		addedUnseen := 0
		for _, item := range out.List {
			rcept := strings.TrimSpace(item.RceptNo)
			if rcept != "" {
				if seenRcept[rcept] {
					continue
				}
				seenRcept[rcept] = true
				addedUnseen++
			}
			all = append(all, item)
		}
		if page > 1 && addedUnseen == 0 {
			break
		}
		if page >= out.TotalPage {
			break
		}
		if page >= maxListPages {
			return nil, c.scrub(fmt.Errorf("opendart: list pagination exceeded %d pages (total_page=%d)", maxListPages, out.TotalPage))
		}
	}
	return all, nil
}

func (c *Client) fetchDocumentPlainText(ctx context.Context, rceptNo string) (string, error) {
	if err := ValidateRceptNo(rceptNo); err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("crtfc_key", c.key)
	q.Set("rcept_no", rceptNo)
	statusCode, body, err := c.getBounded(ctx, "/api/document.xml", q, MaxZipDownloadBytes)
	if err != nil {
		return "", err
	}
	if statusCode == http.StatusOK && !IsValidZipBytes(body) && bytes.Contains(body, []byte("<status>014</status>")) {
		return "", fmt.Errorf("%w: %s", ErrDocumentNotFound, rceptNo)
	}
	if statusCode != http.StatusOK || !IsValidZipBytes(body) {
		return "", c.scrub(fmt.Errorf("opendart document %s invalid zip (status=%d len=%d)", rceptNo, statusCode, len(body)))
	}
	txt, err := readZipBytesPlainText(body, rceptNo+".zip")
	if err != nil {
		return "", c.scrub(err)
	}
	return txt, nil
}

func (c *Client) FetchCorpActions(ctx context.Context, corpCode, stockCode string, fromDate, toDate timeline.Date) ([]CorpActionEvent, error) {
	if err := ValidateCorpCode(corpCode); err != nil {
		return nil, err
	}
	if err := ValidateKRXSymbol(stockCode); err != nil {
		return nil, err
	}
	if fromDate.IsZero() || toDate.IsZero() || fromDate.After(toDate) {
		return nil, fmt.Errorf("opendart: invalid date range %s..%s", fromDate.ISO(), toDate.ISO())
	}
	bgnDe := fromDate.Compact()
	endDe := toDate.Compact()
	var cands []dartCorpActionCandidate

	if body, empty, err := c.fetchDS005Raw(ctx, "/api/fricDecsn.json", corpCode, bgnDe, endDe); err != nil {
		return nil, err
	} else if !empty {
		var resp struct {
			List []struct {
				RceptNo         string `json:"rcept_no"`
				RceptDt         string `json:"rcept_dt"`
				NstkOstkCnt     string `json:"nstk_ostk_cnt"`
				NstkEstkCnt     string `json:"nstk_estk_cnt"`
				BficTisstkOstk  string `json:"bfic_tisstk_ostk"`
				NstkAsstd       string `json:"nstk_asstd"`
				NstkAscntPsOstk string `json:"nstk_ascnt_ps_ostk"`
				Bddd            string `json:"bddd"`
			} `json:"list"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, c.scrub(err)
		}
		for _, row := range resp.List {
			rceptNo := strings.TrimSpace(row.RceptNo)
			rceptDate, err := parseRceptDate(rceptNo, row.RceptDt)
			if err != nil {
				return nil, err
			}
			bddd, hasBddd := parseOpenDARTDate(row.Bddd)
			recDate, okDate := parseOpenDARTDate(row.NstkAsstd)
			var effDate timeline.Date
			if okDate {
				effDate = instrument.KRXExRightsDate(recDate)
			}
			oldShares, okOld := parseOpenDARTInt(row.BficTisstkOstk)
			bonusShares, okBonus := parseOpenDARTInt(row.NstkOstkCnt)
			_, okPref := parseOpenDARTInt(row.NstkEstkCnt)
			ratioTicks, okRatio := parseOpenDARTRatioTicks(row.NstkAscntPsOstk)
			useRatio := !(okOld && okBonus) && !isExplicitZeroNumeric(row.NstkOstkCnt) && !isExplicitZeroNumeric(row.BficTisstkOstk) && okRatio
			if !okDate || !((okOld && okBonus) || useRatio) {
				if !okBonus && !useRatio && okPref {
					continue
				}
				cands = append(cands, dartCorpActionCandidate{
					source:    sourceFric,
					bddd:      bddd,
					hasBddd:   hasBddd,
					preShares: oldShares,
					withdrawn: true,
					event: CorpActionEvent{
						RceptNo:       rceptNo,
						RceptDate:     rceptDate,
						CorpCode:      corpCode,
						StockCode:     stockCode,
						Kind:          ActionSplit,
						EffectiveDate: effDate,
					},
				})
				continue
			}
			var num, den int64
			if okOld && okBonus {
				sum, err := fixed.CheckedAdd(oldShares, bonusShares)
				if err != nil {
					return nil, err
				}
				num = sum
				den = oldShares
			} else {
				sum, err := fixed.CheckedAdd(fixed.Scale, ratioTicks)
				if err != nil {
					return nil, err
				}
				num = sum
				den = fixed.Scale
			}
			cands = append(cands, dartCorpActionCandidate{
				source:    sourceFric,
				bddd:      bddd,
				hasBddd:   hasBddd,
				preShares: oldShares,
				event: CorpActionEvent{
					RceptNo:       rceptNo,
					RceptDate:     rceptDate,
					CorpCode:      corpCode,
					StockCode:     stockCode,
					Kind:          ActionSplit,
					EffectiveDate: effDate,
					Num:           num,
					Den:           den,
				},
			})
		}
	}

	if body, empty, err := c.fetchDS005Raw(ctx, "/api/crDecsn.json", corpCode, bgnDe, endDe); err != nil {
		return nil, err
	} else if !empty {
		var resp struct {
			List []struct {
				RceptNo        string `json:"rcept_no"`
				RceptDt        string `json:"rcept_dt"`
				BfcrTisstkOstk string `json:"bfcr_tisstk_ostk"`
				AtcrTisstkOstk string `json:"atcr_tisstk_ostk"`
				BfcrTisstkEstk string `json:"bfcr_tisstk_estk"`
				AtcrTisstkEstk string `json:"atcr_tisstk_estk"`
				CrStd          string `json:"cr_std"`
				Bddd           string `json:"bddd"`
			} `json:"list"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, c.scrub(err)
		}
		for _, row := range resp.List {
			rceptNo := strings.TrimSpace(row.RceptNo)
			rceptDate, err := parseRceptDate(rceptNo, row.RceptDt)
			if err != nil {
				return nil, err
			}
			bddd, hasBddd := parseOpenDARTDate(row.Bddd)
			effDate, okDate := parseOpenDARTDate(row.CrStd)
			beforeShares, okBefore := parseOpenDARTInt(row.BfcrTisstkOstk)
			afterShares, okAfter := parseOpenDARTInt(row.AtcrTisstkOstk)
			beforePref, okBfPref := parseOpenDARTInt(row.BfcrTisstkEstk)
			afterPref, okAtPref := parseOpenDARTInt(row.AtcrTisstkEstk)
			if !okDate || !okBefore || !okAfter || beforeShares == afterShares {
				if okDate && okBefore && okAfter && beforeShares == afterShares && okBfPref && okAtPref && beforePref != afterPref {
					continue
				}
				cands = append(cands, dartCorpActionCandidate{
					source:    sourceCr,
					bddd:      bddd,
					hasBddd:   hasBddd,
					preShares: beforeShares,
					withdrawn: true,
					event: CorpActionEvent{
						RceptNo:       rceptNo,
						RceptDate:     rceptDate,
						CorpCode:      corpCode,
						StockCode:     stockCode,
						Kind:          ActionSplit,
						EffectiveDate: effDate,
					},
				})
				continue
			}
			cands = append(cands, dartCorpActionCandidate{
				source:    sourceCr,
				bddd:      bddd,
				hasBddd:   hasBddd,
				preShares: beforeShares,
				event: CorpActionEvent{
					RceptNo:       rceptNo,
					RceptDate:     rceptDate,
					CorpCode:      corpCode,
					StockCode:     stockCode,
					Kind:          ActionSplit,
					EffectiveDate: effDate,
					Num:           afterShares,
					Den:           beforeShares,
				},
			})
		}
	}

	if body, empty, err := c.fetchDS005Raw(ctx, "/api/piicDecsn.json", corpCode, bgnDe, endDe); err != nil {
		return nil, err
	} else if !empty {
		var resp struct {
			List []struct {
				RceptNo          string `json:"rcept_no"`
				RceptDt          string `json:"rcept_dt"`
				IcMthn           string `json:"ic_mthn"`
				NstkOstkCnt      string `json:"nstk_ostk_cnt"`
				NstkEstkCnt      string `json:"nstk_estk_cnt"`
				BficTisstkOstk   string `json:"bfic_tisstk_ostk"`
				NstkAsstd        string `json:"nstk_asstd"`
				NstkAscntPsOstk  string `json:"nstk_ascnt_ps_ostk"`
				DfnIssuPrcOstk   string `json:"dfn_issu_prc_ostk"`
				NstkIssuPrcOstk  string `json:"nstk_issu_prc_ostk"`
				PlandIssuPrcOstk string `json:"pland_issu_prc_ostk"`
				IssuPrcOstk      string `json:"issu_prc_ostk"`
				Bddd             string `json:"bddd"`
			} `json:"list"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, c.scrub(err)
		}
		for _, row := range resp.List {
			rceptNo := strings.TrimSpace(row.RceptNo)
			rceptDate, err := parseRceptDate(rceptNo, row.RceptDt)
			if err != nil {
				return nil, err
			}
			mth := strings.ReplaceAll(row.IcMthn, " ", "")
			if strings.Contains(mth, "제3자") {
				continue
			}
			if strings.Contains(mth, "일반공모") && !strings.Contains(mth, "주주") {
				continue
			}
			bddd, hasBddd := parseOpenDARTDate(row.Bddd)
			recDate, okDate := parseOpenDARTDate(row.NstkAsstd)
			var effDate timeline.Date
			if okDate {
				effDate = instrument.KRXExRightsDate(recDate)
			}
			oldShares, okOld := parseOpenDARTInt(row.BficTisstkOstk)
			newShares, okNew := parseOpenDARTInt(row.NstkOstkCnt)
			_, okPref := parseOpenDARTInt(row.NstkEstkCnt)
			ratioTicks, okRatio := parseOpenDARTRatioTicks(row.NstkAscntPsOstk)
			useRatio := !(okOld && okNew) && !isExplicitZeroNumeric(row.NstkOstkCnt) && !isExplicitZeroNumeric(row.BficTisstkOstk) && okRatio
			if !okDate || !((okOld && okNew) || useRatio) {
				if !okNew && !useRatio && okPref {
					continue
				}
				cands = append(cands, dartCorpActionCandidate{
					source:    sourcePiic,
					bddd:      bddd,
					hasBddd:   hasBddd,
					preShares: oldShares,
					withdrawn: true,
					event: CorpActionEvent{
						RceptNo:       rceptNo,
						RceptDate:     rceptDate,
						CorpCode:      corpCode,
						StockCode:     stockCode,
						Kind:          ActionRightsIssue,
						EffectiveDate: effDate,
					},
				})
				continue
			}
			var num, den int64
			if okOld && okNew {
				num = newShares
				den = oldShares
			} else {
				num = ratioTicks
				den = fixed.Scale
			}
			var issuePx fixed.Price
			for _, rawPx := range []string{row.DfnIssuPrcOstk, row.NstkIssuPrcOstk, row.PlandIssuPrcOstk, row.IssuPrcOstk} {
				if won, ok := parseOpenDARTInt(rawPx); ok {
					px, err := fixed.PriceFromInt(won)
					if err != nil {
						return nil, err
					}
					issuePx = px
					break
				}
			}
			cands = append(cands, dartCorpActionCandidate{
				source:    sourcePiic,
				bddd:      bddd,
				hasBddd:   hasBddd,
				preShares: oldShares,
				event: CorpActionEvent{
					RceptNo:       rceptNo,
					RceptDate:     rceptDate,
					CorpCode:      corpCode,
					StockCode:     stockCode,
					Kind:          ActionRightsIssue,
					EffectiveDate: effDate,
					Num:           num,
					Den:           den,
					CashPerShare:  issuePx,
				},
			})
		}
	}

	majorItems, err := c.fetchCorpMajorIssueList(ctx, corpCode, bgnDe, endDe)
	if err != nil {
		return nil, err
	}
	amendByRcept := make(map[string]bool)
	for _, it := range majorItems {
		if it.CorpCode != "" && strings.TrimSpace(it.CorpCode) != corpCode {
			continue
		}
		if it.StockCode != "" && strings.TrimSpace(it.StockCode) != stockCode {
			continue
		}
		if isAmendmentReportTitle(it.ReportNm) {
			amendByRcept[strings.TrimSpace(it.RceptNo)] = true
		}
	}
	for i := range cands {
		if amendByRcept[cands[i].event.RceptNo] {
			cands[i].isAmend = true
		}
	}
	for _, it := range majorItems {
		if it.CorpCode != "" && strings.TrimSpace(it.CorpCode) != corpCode {
			continue
		}
		if it.StockCode != "" && strings.TrimSpace(it.StockCode) != stockCode {
			continue
		}
		if !MatchesStockSplitTitle(it.ReportNm) {
			continue
		}
		if strings.Contains(stripInlineSpaces(it.ReportNm), "첨부정정") {
			continue
		}
		rceptNo := strings.TrimSpace(it.RceptNo)
		rceptDate, err := parseRceptDate(rceptNo, it.RceptDt)
		if err != nil {
			return nil, err
		}
		plainText, docErr := c.fetchDocumentPlainText(ctx, rceptNo)
		if docErr != nil {
			if errors.Is(docErr, ErrDocumentNotFound) {
				compactNm := stripInlineSpaces(it.ReportNm)
				if strings.Contains(compactNm, "철회") || strings.Contains(compactNm, "취소") {
					cands = append(cands, dartCorpActionCandidate{
						source:    sourceSplitDoc,
						isAmend:   true,
						withdrawn: true,
						event: CorpActionEvent{
							RceptNo:   rceptNo,
							RceptDate: rceptDate,
							CorpCode:  corpCode,
							StockCode: stockCode,
							Kind:      ActionSplit,
						},
					})
				}
				continue
			}
			return nil, docErr
		}
		if cand, ok := parseStockSplitCandidate(rceptNo, rceptDate, corpCode, stockCode, it.ReportNm, plainText); ok {
			cands = append(cands, cand)
		}
	}

	return dedupCorpActionCandidates(cands), nil
}
