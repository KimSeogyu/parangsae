package opendart

import "strings"

func isCellTagName(name string) bool {
	return strings.EqualFold(name, "TD") ||
		strings.EqualFold(name, "TH") ||
		strings.EqualFold(name, "TE") ||
		strings.EqualFold(name, "TU")
}

func isBlockCloseTagName(name string) bool {
	return strings.EqualFold(name, "P") ||
		strings.EqualFold(name, "DIV") ||
		strings.EqualFold(name, "TITLE") ||
		strings.EqualFold(name, "SECTION")
}

func isAlphaNumByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func splitXMLTagName(inner string) (string, string, bool) {
	s := strings.TrimLeft(inner, " \t\r\n")
	if s == "" || s[0] == '?' || s[0] == '!' {
		return "", "", false
	}
	closing := false
	if s[0] == '/' {
		closing = true
		s = strings.TrimLeft(s[1:], " \t\r\n")
	}
	end := 0
	for end < len(s) && isAlphaNumByte(s[end]) {
		end++
	}
	return s[:end], s, closing
}

func parseXMLTagToken(inner string) (string, bool, bool) {
	name, s, closing := splitXMLTagName(inner)
	if name == "" {
		return "", false, false
	}
	selfClosing := !closing && strings.HasSuffix(strings.TrimRight(s, " \t\r\n"), "/")
	return name, closing, selfClosing
}

func classifyTableOrCellTag(name string, closing, selfClosing bool) byte {
	if strings.EqualFold(name, "TABLE") {
		if closing {
			return tagTableClose
		}
		if selfClosing {
			return tagRowBreak
		}
		return tagTableOpen
	}
	if strings.EqualFold(name, "TR") {
		return tagRowBreak
	}
	if !isCellTagName(name) {
		return 0
	}
	if closing {
		return tagCellClose
	}
	if selfClosing {
		return tagCellSelfClose
	}
	return tagCellOpen
}

func classifyXMLTag(inner string) byte {
	name, closing, selfClosing := parseXMLTagToken(inner)
	if name == "" {
		return 0
	}
	if !closing && strings.EqualFold(name, "BR") {
		return '\n'
	}
	if tok := classifyTableOrCellTag(name, closing, selfClosing); tok != 0 {
		return tok
	}
	if closing && isBlockCloseTagName(name) {
		return '\n'
	}
	return 0
}

func isTableStructureTagName(name string) bool {
	switch strings.ToUpper(name) {
	case "TABLE", "TBODY", "THEAD", "TR", "TD", "TH", "TE", "TU", "COLGROUP", "COL":
		return true
	default:
		return false
	}
}

func isTableStructureTag(inner string) bool {
	name, rest, _ := splitXMLTagName(inner)
	if !isTableStructureTagName(name) {
		return false
	}
	if len(rest) == len(name) {
		return true
	}
	switch rest[len(name)] {
	case ' ', '\t', '\r', '\n', '\f', '/':
		return true
	default:
		return false
	}
}
