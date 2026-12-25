package opendart

import (
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	reDARTYMD        = regexp.MustCompile(`(\d{4})\s*(?:년|[-./])\s*(\d{1,2})\s*(?:월|[-./])\s*(\d{1,2})\s*일?`)
	reDARTCompactYMD = regexp.MustCompile(`(?:^|[^\d])(\d{8})(?:$|[^\d])`)
)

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

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func parseOpenDARTInt(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" {
		return 0, false
	}
	cleaned := strings.ReplaceAll(s, ",", "")
	if !isAllASCIIDigits(cleaned) {
		return 0, false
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

func parseOpenDARTRatio(raw string) (fixed.Int128, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" {
		return fixed.Int128{}, false
	}
	s = strings.ReplaceAll(s, ",", "")
	if dot := strings.IndexByte(s, '.'); dot >= 0 && len(s)-(dot+1) > 12 {
		s = s[:dot+1+12]
	}
	v, err := fixed.ParseInt128(s)
	if err != nil || v.Sign() <= 0 {
		return fixed.Int128{}, false
	}
	return v, true
}

func bigIntToRawInt64(v *big.Int) (int64, error) {
	if v.Sign() < 0 || v.BitLen() > 127 {
		return 0, fixed.ErrOverflow
	}
	var buf [16]byte
	v.FillBytes(buf[:])
	return fixed.Int128FromBytes16(buf).RawToInt64()
}

func reduceRatio128(num, den fixed.Int128) (int64, int64, error) {
	if num.Sign() <= 0 || den.Sign() <= 0 {
		return 0, 0, fixed.ErrNegative
	}
	nb := num.BigInt()
	db := den.BigInt()
	g := new(big.Int).GCD(nil, nil, nb, db)
	nb.Quo(nb, g)
	db.Quo(db, g)
	n64, err := bigIntToRawInt64(nb)
	if err != nil {
		return 0, 0, err
	}
	d64, err := bigIntToRawInt64(db)
	if err != nil {
		return 0, 0, err
	}
	return n64, d64, nil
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
	return trimmed == "-" ||
		strings.HasPrefix(trimmed, "- ") ||
		strings.HasPrefix(trimmed, "-\t") ||
		strings.HasPrefix(trimmed, "미정") ||
		strings.HasPrefix(trimmed, "해당없음")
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

func extractDateAfterLabelInLines(lines []string, label string) (timeline.Date, bool) {
	for idx, line := range lines {
		_, endPos, found := findCompactSubstringBounds(line, label)
		if !found {
			continue
		}
		rest := line[endPos:]
		if isExplicitUndeterminedValue(rest) {
			return timeline.Date{}, false
		}
		if dt, ok := extractFirstDateInText(rest); ok {
			return dt, true
		}
		if idx+1 >= len(lines) {
			continue
		}
		nextLine := strings.TrimSpace(lines[idx+1])
		if isExplicitUndeterminedValue(nextLine) || hasOtherScheduleLabel(nextLine) {
			return timeline.Date{}, false
		}
		if dt, ok := extractFirstDateInText(nextLine); ok {
			return dt, true
		}
	}
	return timeline.Date{}, false
}

func extractDateAfterLabels(plainText string, compactLabels []string) (timeline.Date, bool) {
	lines := strings.Split(plainText, "\n")
	for _, label := range compactLabels {
		if dt, ok := extractDateAfterLabelInLines(lines, label); ok {
			return dt, true
		}
	}
	return timeline.Date{}, false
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
