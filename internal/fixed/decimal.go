package fixed

import "strings"

func isValidCommaGrouping(s string) bool {
	firstComma := strings.IndexByte(s, ',')
	if firstComma < 1 || firstComma > 3 || len(s) <= firstComma || (len(s)-firstComma)%4 != 0 {
		return false
	}
	for i := 0; i < firstComma; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	for pos := firstComma; pos < len(s); pos += 4 {
		if s[pos] != ',' {
			return false
		}
		for j := 1; j <= 3; j++ {
			c := s[pos+j]
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

func stripDecimalSign(s string) (string, bool) {
	switch s[0] {
	case '-':
		return s[1:], true
	case '+':
		return s[1:], false
	default:
		return s, false
	}
}
