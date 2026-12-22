package opendart

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

func lookupCP949Pair(b, t byte) (rune, bool) {
	if b < 0x81 || b > 0xFE || t < 0x41 || t > 0xFE || t == 0x7F {
		return 0, false
	}
	idx := int(b-0x81)*190 + int(t-0x41)
	r := cp949Table[idx]
	return rune(r), r != 0
}

func DecodeCP949(raw []byte) string {
	var sb strings.Builder
	sb.Grow(len(raw))
	for i := 0; i < len(raw); {
		b := raw[i]
		if b < 0x80 {
			sb.WriteByte(b)
			i++
			continue
		}
		if i+1 < len(raw) {
			if r, ok := lookupCP949Pair(b, raw[i+1]); ok {
				sb.WriteRune(r)
				i += 2
				continue
			}
		}
		sb.WriteRune(utf8.RuneError)
		i++
	}
	return sb.String()
}

func extractXMLPrologEncoding(s string) string {
	end := strings.Index(s, "?>")
	if end <= 5 {
		return ""
	}
	prolog := strings.ToLower(s[5:end])
	idx := strings.Index(prolog, "encoding")
	if idx < 0 {
		return ""
	}
	rest := strings.TrimLeft(prolog[idx+len("encoding"):], " \t\r\n")
	if !strings.HasPrefix(rest, "=") {
		return ""
	}
	rest = strings.TrimLeft(rest[1:], " \t\r\n")
	if len(rest) < 2 || (rest[0] != '"' && rest[0] != '\'') {
		return ""
	}
	qEnd := strings.IndexByte(rest[1:], rest[0])
	if qEnd <= 0 {
		return ""
	}
	return strings.TrimSpace(rest[1 : 1+qEnd])
}

func isCharsetTokenStop(b byte) bool {
	return b == '"' || b == '\'' || b == ';' || b == ' ' || b == '>' || b == '/'
}

func extractMetaCharsetFromTag(tag string) string {
	tagLower := strings.ToLower(tag)
	idx := strings.Index(tagLower, "charset=")
	if idx < 0 {
		return ""
	}
	rest := strings.TrimLeft(tagLower[idx+len("charset="):], " \t\"'")
	j := 0
	for j < len(rest) && !isCharsetTokenStop(rest[j]) {
		j++
	}
	return rest[:j]
}

func extractMetaCharset(s string) string {
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "<!--") {
			end := strings.Index(s[i+4:], "-->")
			if end < 0 {
				return ""
			}
			i += 4 + end + 3
			continue
		}
		if s[i] == '<' && hasPrefixFoldASCII(s[i:], "<meta") {
			end := findXMLTagEnd(s, i)
			if end < 0 {
				return ""
			}
			if cs := extractMetaCharsetFromTag(s[i : end+1]); cs != "" {
				return cs
			}
			i = end + 1
			continue
		}
		i++
	}
	return ""
}

func declaredXMLEncoding(raw []byte) string {
	headLen := 512
	if len(raw) < headLen {
		headLen = len(raw)
	}
	head := string(bytes.TrimPrefix(raw[:headLen], []byte{0xEF, 0xBB, 0xBF}))
	s := strings.TrimLeft(head, " \t\r\n")
	if hasPrefixFoldASCII(s, "<?xml") {
		return extractXMLPrologEncoding(s)
	}
	return extractMetaCharset(s)
}

func isCP949EncodingName(enc string) bool {
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "euc-kr", "euckr", "cp949", "ms949", "ks_c_5601", "ks_c_5601-1987", "x-windows-949":
		return true
	default:
		return false
	}
}

func isXMLTagStartByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '/' || b == '?' || b == '!'
}

func findXMLTagEnd(s string, start int) int {
	if start+1 >= len(s) || !isXMLTagStartByte(s[start+1]) {
		return -1
	}
	var quote byte
	for j := start + 1; j < len(s); j++ {
		c := s[j]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return j
		}
	}
	return -1
}

func DecodeKoreanXML(raw []byte) string {
	enc := declaredXMLEncoding(raw)
	isDeclaredCP949 := isCP949EncodingName(enc)
	if utf8.Valid(raw) && !isDeclaredCP949 {
		return string(raw)
	}
	return DecodeCP949(raw)
}

func hasPrefixFoldASCII(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		if toLowerASCII(s[i]) != toLowerASCII(prefix[i]) {
			return false
		}
	}
	return true
}
