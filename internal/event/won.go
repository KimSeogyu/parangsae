package event

import (
	"regexp"
	"strings"

	"parangsae/internal/fixed"
)

var (
	reForeignPrefix = regexp.MustCompile(`(?i)(?:^|[\s:|(\[/,])(?:USD|US\$|\$|EUR|€|JPY|¥|CNY|RMB|GBP|£|HKD|SGD|AUD|CAD|CHF|달러|유로|엔화|위안|파운드)\s*$`)
	reForeignSuffix = regexp.MustCompile(`(?i)^\s*(?:USD|US\$|EUR|JPY|CNY|RMB|GBP|HKD|SGD|AUD|CAD|CHF|달러|유로|엔화|위안|파운드)(?:$|[\s,.)\]/|;])`)
	reWonCompound   = regexp.MustCompile(`(?:\(\s*|\-\s*|△\s*|▲\s*)?([0-9][0-9,]*(?:\.[0-9]+)?)\s*조(?:\s*원)?(?:\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*억(?:\s*원)?)?`)
	reWonSuffix     = regexp.MustCompile(`(\(|△|▲|\-)?\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*(조\s*원|억\s*원|백\s*만\s*원|천\s*원|원)\s*\)?`)
)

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

func isForeignCurrencyAround(seg string, start, end int) bool {
	prefix := strings.TrimRight(seg[:start], " \t(△▲-+")
	if reForeignPrefix.MatchString(prefix) {
		return true
	}
	return reForeignSuffix.MatchString(seg[end:])
}

func isUnaryNegSign(seg string, matchStart int, sign string) bool {
	if sign == "" {
		return false
	}
	if sign != "-" {
		return true
	}
	if matchStart > 0 {
		prev := seg[matchStart-1]
		if isASCIIDigit(prev) || prev == '.' {
			return false
		}
	}
	return !strings.HasSuffix(strings.TrimRight(seg[:matchStart], " \t"), "일")
}

func pickWonMatchKind(mc, ms, mp []int, workLen int) int {
	bestKind := 0
	bestStart := workLen + 1
	if len(mc) >= 4 && mc[2] < bestStart {
		bestStart = mc[2]
		bestKind = 1
	}
	if len(ms) == 8 && ms[4] < bestStart {
		bestStart = ms[4]
		bestKind = 2
	}
	if len(mp) == 6 && mp[4] < bestStart {
		bestKind = 3
	}
	return bestKind
}

func parseWonCompound(work string, mc []int) (int64, bool) {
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
	total, ok := parseScaledDecimalInt64(work[mc[2]:mc[3]], 1_000_000_000_000, false)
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

func parseWonUnitMatch(work string, m []int, unit string) (int64, bool) {
	if isForeignCurrencyAround(work, m[0], m[1]) {
		return 0, false
	}
	sign := ""
	if m[2] >= 0 && m[3] > m[2] {
		sign = work[m[2]:m[3]]
	}
	neg := isUnaryNegSign(work, m[0], sign)
	return parseScaledDecimalInt64(work[m[4]:m[5]], wonUnitMult(unit), neg)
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
	switch pickWonMatchKind(mc, ms, mp, len(work)) {
	case 1:
		return parseWonCompound(work, mc)
	case 2:
		return parseWonUnitMatch(work, ms, work[ms[6]:ms[7]])
	case 3:
		return parseWonUnitMatch(work, mp, unit)
	default:
		return 0, false
	}
}
