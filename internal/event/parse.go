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
	reUnitHeader  = regexp.MustCompile(`단\s*위\s*[:\s]\s*(조\s*원|억\s*원|백\s*만\s*원|천\s*원|원)`)
	reUnitShare   = regexp.MustCompile(`단\s*위\s*[:\s]\s*(천\s*주|만\s*주|주)`)
	reYMD         = regexp.MustCompile(YMDCapturePat)
	reWonCompound = regexp.MustCompile(`(?:\(\s*|\-\s*|△\s*|▲\s*)?([0-9][0-9,]*(?:\.[0-9]+)?)\s*조(?:\s*원)?(?:\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*억(?:\s*원)?)?`)
	reWonSuffix   = regexp.MustCompile(`(\(|△|▲|\-)?\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*(조\s*원|억\s*원|백\s*만\s*원|천\s*원|원)\s*\)?`)
	rePlainNum    = regexp.MustCompile(`(\(|△|▲|\-)?\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*\)?`)
	rePct         = regexp.MustCompile(`(\(|△|▲|\-)?\s*([0-9]+(?:\.[0-9]+)?)\s*%\s*\)?`)
	reDateRange   = regexp.MustCompile(YMDCapturePat + `[^\n0-9]{0,20}(?:~|-|∼|～|부터)[^\n0-9]{0,20}` + YMDCapturePat)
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
	if strings.HasPrefix(t, "(") && strings.HasSuffix(t, ")") {
		neg = true
		t = strings.TrimSpace(t[1 : len(t)-1])
	}
	for _, pfx := range []string{"-", "△", "▲"} {
		if strings.HasPrefix(t, pfx) {
			neg = true
			t = strings.TrimSpace(strings.TrimPrefix(t, pfx))
		}
	}
	t = strings.TrimPrefix(t, "+")
	t = strings.ReplaceAll(strings.TrimSpace(t), ",", "")
	if t == "" {
		return 0, false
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

func ParseWonKRW(segment, headerUnit string) (int64, bool) {
	if mc := reWonCompound.FindStringSubmatchIndex(segment); len(mc) >= 4 {
		raw := segment[mc[0]:mc[1]]
		neg := strings.ContainsAny(raw, "(△▲-")
		joStr := segment[mc[2]:mc[3]]
		total, ok := parseScaledDecimalInt64(joStr, 1_000_000_000_000, false)
		if !ok {
			return 0, false
		}
		if len(mc) >= 6 && mc[4] >= 0 && mc[5] > mc[4] {
			eok, ok2 := parseScaledDecimalInt64(segment[mc[4]:mc[5]], 100_000_000, false)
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
	if ms := reWonSuffix.FindStringSubmatch(segment); len(ms) == 4 {
		neg := ms[1] != ""
		return parseScaledDecimalInt64(ms[2], wonUnitMult(ms[3]), neg)
	}
	if mp := rePlainNum.FindStringSubmatch(segment); len(mp) == 3 {
		neg := mp[1] != ""
		return parseScaledDecimalInt64(mp[2], wonUnitMult(headerUnit), neg)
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
	return text[loc[1]:end]
}
