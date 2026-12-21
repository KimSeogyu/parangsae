package event

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/timeline"
)

const YMDCapturePat = `(20[0-9]{2})\s*(?:년|\.|/|-)\s*([0-9]{1,2})\s*(?:월|\.|/|-)\s*([0-9]{1,2})\s*(?:일|\.)?`

var (
	reUnitHeader           = regexp.MustCompile(`단\s*위\s*[:\s]\s*(조\s*원|억\s*원|백\s*만\s*원|천\s*원|원)`)
	reInlineWonUnit        = regexp.MustCompile(`^\s*\(\s*(?:단\s*위\s*[:\s]\s*)?(조\s*원|억\s*원|백\s*만\s*원|천\s*원|원)\s*\)`)
	reInlineForeignUnit    = regexp.MustCompile(`(?i)^\s*\(\s*(?:단\s*위\s*[:\s]\s*)?(?:USD|US\$|EUR|JPY|CNY|RMB|GBP|HKD|SGD|AUD|CAD|CHF|달러|유로|엔화?|위안|파운드)\s*\)`)
	reForeignPrefix        = regexp.MustCompile(`(?i)(?:^|[\s:|(\[/,])(?:USD|US\$|\$|EUR|€|JPY|¥|CNY|RMB|GBP|£|HKD|SGD|AUD|CAD|CHF|달러|유로|엔화|위안|파운드)\s*$`)
	reForeignSuffix        = regexp.MustCompile(`(?i)^\s*(?:USD|US\$|EUR|JPY|CNY|RMB|GBP|HKD|SGD|AUD|CAD|CHF|달러|유로|엔화|위안|파운드)(?:$|[\s,.)\]/|;])`)
	reDateWithTrailingDash = regexp.MustCompile(YMDCapturePat + `\s*(?:~|-|∼|～)?`)
	reUnitShare            = regexp.MustCompile(`단\s*위\s*[:\s]\s*(천\s*주|만\s*주|주)`)
	reYMD                  = regexp.MustCompile(YMDCapturePat)
	reWonCompound          = regexp.MustCompile(`(?:\(\s*|\-\s*|△\s*|▲\s*)?([0-9][0-9,]*(?:\.[0-9]+)?)\s*조(?:\s*원)?(?:\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*억(?:\s*원)?)?`)
	reWonSuffix            = regexp.MustCompile(`(\(|△|▲|\-)?\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*(조\s*원|억\s*원|백\s*만\s*원|천\s*원|원)\s*\)?`)
	rePlainNum             = regexp.MustCompile(`(\(|△|▲|\-)?\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*\)?`)
	rePct                  = regexp.MustCompile(`(\(|△|▲|\-)?\s*([0-9]+(?:\.[0-9]+)?)\s*%\s*\)?`)
	reDateRange            = regexp.MustCompile(YMDCapturePat + `[^\n0-9]{0,20}(?:~|-|∼|～|부터)[^\n0-9]{0,20}` + YMDCapturePat)
)

func StripInlineSpaces(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\u00a0' || r == '\u3000' {
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

func ParseStrictYMD(ys, ms, ds string) timeline.Date {
	y, err1 := strconv.Atoi(ys)
	m, err2 := strconv.Atoi(ms)
	d, err3 := strconv.Atoi(ds)
	if err1 != nil || err2 != nil || err3 != nil || y < 1990 || y > 2100 || m < 1 || m > 12 || d < 1 || d > 31 {
		return timeline.Date{}
	}
	dt := timeline.MakeDate(y, time.Month(m), d)
	if dt.Year() != y || int(dt.Month()) != m || dt.Day() != d {
		return timeline.Date{}
	}
	return dt
}

func ParseFirstDate(s string) timeline.Date {
	m := reYMD.FindStringSubmatch(s)
	if len(m) != 4 {
		return timeline.Date{}
	}
	return ParseStrictYMD(m[1], m[2], m[3])
}

func ParseDateRange(s string) (timeline.Date, timeline.Date) {
	m := reDateRange.FindStringSubmatch(s)
	if len(m) != 7 {
		return timeline.Date{}, timeline.Date{}
	}
	return ParseStrictYMD(m[1], m[2], m[3]), ParseStrictYMD(m[4], m[5], m[6])
}

func DetectTableWonUnit(text string) string {
	m := reUnitHeader.FindStringSubmatch(text)
	if len(m) != 2 {
		return "원"
	}
	return StripInlineSpaces(m[1])
}

func DetectTableShareUnit(text string) string {
	m := reUnitShare.FindStringSubmatch(text)
	if len(m) != 2 {
		return "주"
	}
	return StripInlineSpaces(m[1])
}

func wonUnitMult(unit string) int64 {
	switch StripInlineSpaces(unit) {
	case "조원", "조":
		return 1_000_000_000_000
	case "억원", "억":
		return 100_000_000
	case "백만원":
		return 1_000_000
	case "천원":
		return 1_000
	default:
		return 1
	}
}

func shareUnitMult(unit string) int64 {
	switch StripInlineSpaces(unit) {
	case "만주":
		return 10_000
	case "천주":
		return 1_000
	default:
		return 1
	}
}

func parseScaledDecimalInt64(numStr string, mult int64, neg bool) (int64, bool) {
	clean := strings.ReplaceAll(strings.TrimSpace(numStr), ",", "")
	if clean == "" || mult <= 0 {
		return 0, false
	}
	wholePart, fracPart, hasDot := strings.Cut(clean, ".")
	if wholePart == "" {
		return 0, false
	}
	whole, err := strconv.ParseInt(wholePart, 10, 64)
	if err != nil || whole < 0 {
		return 0, false
	}
	res, err := fixed.CheckedMul(whole, mult)
	if err != nil {
		return 0, false
	}
	if hasDot && len(fracPart) > 0 {
		m := mult
		for i := 0; i < len(fracPart); i++ {
			ch := fracPart[i]
			if ch < '0' || ch > '9' {
				return 0, false
			}
			m /= 10
			if m == 0 {
				break
			}
			add, err := fixed.CheckedMul(int64(ch-'0'), m)
			if err != nil {
				return 0, false
			}
			res, err = fixed.CheckedAdd(res, add)
			if err != nil {
				return 0, false
			}
		}
	}
	if neg {
		if res == math.MinInt64 {
			return 0, false
		}
		res = -res
	}
	return res, true
}

func ParseSignedInt(s string) (int64, bool) {
	t := strings.TrimSpace(s)
	if t == "" || t == "-" {
		return 0, false
	}
	neg := false
	hasSign := false
	if strings.HasPrefix(t, "(") && strings.HasSuffix(t, ")") {
		neg = true
		hasSign = true
		t = strings.TrimSpace(t[1 : len(t)-1])
	}
	if !hasSign {
		for _, pfx := range []string{"-", "△", "▲"} {
			if strings.HasPrefix(t, pfx) {
				neg = true
				hasSign = true
				t = strings.TrimSpace(strings.TrimPrefix(t, pfx))
				break
			}
		}
	}
	if !hasSign && strings.HasPrefix(t, "+") {
		t = strings.TrimSpace(strings.TrimPrefix(t, "+"))
	}
	t = strings.ReplaceAll(strings.TrimSpace(t), ",", "")
	if t == "" {
		return 0, false
	}
	for i := 0; i < len(t); i++ {
		if t[i] < '0' || t[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(t, 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	if neg {
		return -v, true
	}
	return v, true
}

func isForeignCurrencyAround(seg string, start, end int) bool {
	prefix := strings.TrimRight(seg[:start], " \t(△▲-+")
	if reForeignPrefix.MatchString(prefix) {
		return true
	}
	if reForeignSuffix.MatchString(seg[end:]) {
		return true
	}
	return false
}

func isUnaryNegSign(seg string, matchStart int, sign string) bool {
	if sign == "" {
		return false
	}
	if sign == "-" {
		if matchStart > 0 {
			prev := seg[matchStart-1]
			if (prev >= '0' && prev <= '9') || prev == '.' {
				return false
			}
		}
		if strings.HasSuffix(strings.TrimRight(seg[:matchStart], " \t"), "일") {
			return false
		}
	}
	return true
}

func ParseWonKRW(segment, headerUnit string) (int64, bool) {
	work := segment
	unit := headerUnit
	if reInlineForeignUnit.MatchString(work) {
		return 0, false
	}
	if mu := reInlineWonUnit.FindStringSubmatchIndex(work); len(mu) == 4 {
		unit = StripInlineSpaces(work[mu[2]:mu[3]])
		work = work[mu[1]:]
	}
	work = reDateWithTrailingDash.ReplaceAllString(work, " ")

	mc := reWonCompound.FindStringSubmatchIndex(work)
	ms := reWonSuffix.FindStringSubmatchIndex(work)
	mp := rePlainNum.FindStringSubmatchIndex(work)

	bestKind := 0
	bestStart := len(work) + 1
	if len(mc) >= 4 && mc[2] < bestStart {
		bestStart = mc[2]
		bestKind = 1
	}
	if len(ms) == 8 && ms[4] < bestStart {
		bestStart = ms[4]
		bestKind = 2
	}
	if len(mp) == 6 && mp[4] < bestStart {
		bestStart = mp[4]
		bestKind = 3
	}

	if bestKind == 1 || (len(mc) >= 4 && mc[2] == bestStart) {
		if isForeignCurrencyAround(work, mc[0], mc[1]) {
			return 0, false
		}
		raw := work[mc[0]:mc[1]]
		sign := ""
		if strings.HasPrefix(raw, "(") || strings.HasPrefix(raw, "△") || strings.HasPrefix(raw, "▲") {
			sign = raw[:1]
		} else if strings.HasPrefix(raw, "-") {
			sign = "-"
		}
		neg := isUnaryNegSign(work, mc[0], sign)
		joStr := work[mc[2]:mc[3]]
		total, ok := parseScaledDecimalInt64(joStr, 1_000_000_000_000, false)
		if !ok {
			return 0, false
		}
		if len(mc) >= 6 && mc[4] >= 0 && mc[5] > mc[4] {
			eok, ok2 := parseScaledDecimalInt64(work[mc[4]:mc[5]], 100_000_000, false)
			if !ok2 {
				return 0, false
			}
			var err error
			total, err = fixed.CheckedAdd(total, eok)
			if err != nil {
				return 0, false
			}
		}
		if neg {
			total = -total
		}
		return total, true
	}
	if bestKind == 2 || (len(ms) == 8 && ms[4] == bestStart) {
		if isForeignCurrencyAround(work, ms[0], ms[1]) {
			return 0, false
		}
		sign := ""
		if ms[2] >= 0 && ms[3] > ms[2] {
			sign = work[ms[2]:ms[3]]
		}
		neg := isUnaryNegSign(work, ms[0], sign)
		return parseScaledDecimalInt64(work[ms[4]:ms[5]], wonUnitMult(work[ms[6]:ms[7]]), neg)
	}
	if bestKind == 3 {
		if isForeignCurrencyAround(work, mp[0], mp[1]) {
			return 0, false
		}
		sign := ""
		if mp[2] >= 0 && mp[3] > mp[2] {
			sign = work[mp[2]:mp[3]]
		}
		neg := isUnaryNegSign(work, mp[0], sign)
		return parseScaledDecimalInt64(work[mp[4]:mp[5]], wonUnitMult(unit), neg)
	}
	return 0, false
}

func ParseShares(segment, headerUnit string) (int64, bool) {
	re := regexp.MustCompile(`(\(|△|▲|\-)?\s*([0-9][0-9,]*)\s*(만\s*주|천\s*주|주)\s*\)?`)
	if ms := re.FindStringSubmatch(segment); len(ms) == 4 {
		return parseScaledDecimalInt64(ms[2], shareUnitMult(ms[3]), ms[1] != "")
	}
	if mp := rePlainNum.FindStringSubmatch(segment); len(mp) == 3 {
		return parseScaledDecimalInt64(mp[2], shareUnitMult(headerUnit), mp[1] != "")
	}
	return 0, false
}

func ParsePctBps(segment string) (fixed.Bps, bool) {
	m := rePct.FindStringSubmatch(segment)
	if len(m) != 3 {
		return fixed.Bps{}, false
	}
	bps, ok := parseScaledDecimalInt64(m[2], 100, m[1] != "")
	if !ok {
		return fixed.Bps{}, false
	}
	return fixed.NewBps(bps), true
}

func AnchorTail(text string, re *regexp.Regexp, maxBytes int) string {
	loc := re.FindStringIndex(text)
	if loc == nil {
		return ""
	}
	end := loc[1] + maxBytes
	if end > len(text) {
		end = len(text)
	}
	tail := text[loc[1]:end]
	if nl := strings.IndexByte(tail, '\n'); nl >= 0 {
		firstLine := tail[:nl]
		stripped := reInlineWonUnit.ReplaceAllString(firstLine, "")
		stripped = reInlineForeignUnit.ReplaceAllString(stripped, "")
		if strings.Trim(stripped, " \t\r:|：-") != "" {
			return firstLine
		}
		rest := tail[nl+1:]
		if nl2 := strings.IndexByte(rest, '\n'); nl2 >= 0 {
			return tail[:nl+1+nl2]
		}
	}
	return tail
}

var keywordNegationCues = []string{
	"없음",
	"없습니다",
	"없다",
	"없이",
	"아니",
	"않",
	"안함",
	"안합",
	"해당없",
	"해당사항없",
	"미해당",
	"미발행",
	"미실시",
	"미발생",
	"제외",
	"불가",
	"금지",
	"여부",
	"될수",
	"할수",
	"가능",
	"경우",
}

func HasUnnegatedKeyword(text string, keywords []string) bool {
	if len(keywords) == 0 {
		return false
	}
	var clauses []string
	var cur strings.Builder
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '\n' || c == '\r' || c == ',' || c == ';' || c == '|' || c == ')' || c == ']' {
			if cur.Len() > 0 {
				clauses = append(clauses, cur.String())
				cur.Reset()
			}
			continue
		}
		if c == '.' {
			prevDigit := i > 0 && text[i-1] >= '0' && text[i-1] <= '9'
			nextDigit := i+1 < len(text) && text[i+1] >= '0' && text[i+1] <= '9'
			if !(prevDigit && nextDigit) {
				if cur.Len() > 0 {
					clauses = append(clauses, cur.String())
					cur.Reset()
				}
				continue
			}
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		clauses = append(clauses, cur.String())
	}
	for _, clause := range clauses {
		compact := StripInlineSpaces(clause)
		if compact == "" {
			continue
		}
		for _, kw := range keywords {
			kwCompact := StripInlineSpaces(kw)
			if kwCompact == "" {
				continue
			}
			for searchFrom := 0; searchFrom < len(compact); {
				rel := strings.Index(compact[searchFrom:], kwCompact)
				if rel < 0 {
					break
				}
				idx := searchFrom + rel
				tail := compact[idx+len(kwCompact):]
				tailRunes := []rune(tail)
				if len(tailRunes) > 24 {
					tail = string(tailRunes[:24])
				}
				negated := false
				for _, neg := range keywordNegationCues {
					if strings.Contains(tail, neg) {
						negated = true
						break
					}
				}
				if !negated {
					return true
				}
				searchFrom = idx + len(kwCompact)
			}
		}
	}
	return false
}
