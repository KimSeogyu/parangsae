package opendart

import (
	"strings"
	"unicode/utf8"
)

const (
	tagCellOpen      byte = '{'
	tagCellClose     byte = '}'
	tagCellSelfClose byte = '%'
	tagTableOpen     byte = '['
	tagTableClose    byte = ']'
	tagRowBreak      byte = '\v'
)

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

func parseXMLTagToken(inner string) (string, bool, bool) {
	s := strings.TrimLeft(inner, " \t\r\n")
	if s == "" || s[0] == '?' || s[0] == '!' {
		return "", false, false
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
	name := s[:end]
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

type xmlTextNormalizer struct {
	out            strings.Builder
	hasContent     bool
	pendingSpace   bool
	pendingNewline bool
	pendingCells   int
	tableCells     []bool
}

func (n *xmlTextNormalizer) curCellOpen() bool {
	return len(n.tableCells) > 0 && n.tableCells[len(n.tableCells)-1]
}

func (n *xmlTextNormalizer) setCurCellOpen(v bool) {
	if len(n.tableCells) == 0 {
		if v {
			n.tableCells = append(n.tableCells, true)
		}
		return
	}
	n.tableCells[len(n.tableCells)-1] = v
}

func (n *xmlTextNormalizer) writePendingCells() {
	if n.hasContent && !n.pendingNewline {
		n.out.WriteByte(' ')
	}
	for k := 0; k < n.pendingCells; k++ {
		if k > 0 {
			n.out.WriteString(" |")
		} else {
			n.out.WriteByte('|')
		}
	}
	n.out.WriteByte(' ')
}

func (n *xmlTextNormalizer) writeVisible(r rune) {
	if n.pendingNewline {
		n.out.WriteByte('\n')
	}
	if n.pendingCells > 0 {
		n.writePendingCells()
	} else if !n.pendingNewline && n.pendingSpace {
		n.out.WriteByte(' ')
	}
	n.pendingNewline = false
	n.pendingSpace = false
	n.pendingCells = 0
	n.out.WriteRune(r)
	n.hasContent = true
}

func (n *xmlTextNormalizer) space() {
	if n.hasContent && !n.pendingNewline {
		n.pendingSpace = true
	}
}

func (n *xmlTextNormalizer) hardLineBreak() {
	if n.hasContent {
		n.pendingNewline = true
		n.pendingSpace = false
	}
	n.pendingCells = 0
}

func (n *xmlTextNormalizer) lineBreak() {
	if !n.hasContent {
		return
	}
	if n.curCellOpen() {
		n.space()
		return
	}
	n.pendingNewline = true
	n.pendingSpace = false
	n.pendingCells = 0
}

func (n *xmlTextNormalizer) emitRune(r rune) {
	if r == '\n' || r == '\r' {
		n.lineBreak()
		return
	}
	if r == ' ' || r == '\t' || r == '\u00a0' || r == '\u3000' {
		n.space()
		return
	}
	n.writeVisible(r)
}

func (n *xmlTextNormalizer) emitTextRunes(s string) {
	for _, r := range s {
		n.emitRune(r)
	}
}

func (n *xmlTextNormalizer) closeCurrentCell() {
	if n.curCellOpen() {
		n.setCurCellOpen(false)
		n.pendingCells++
	}
}

func (n *xmlTextNormalizer) applyTagToken(tok byte) {
	switch tok {
	case '\n':
		n.lineBreak()
	case ' ':
		n.space()
	case tagTableOpen:
		n.tableCells = append(n.tableCells, false)
	case tagTableClose:
		if len(n.tableCells) > 0 {
			n.tableCells = n.tableCells[:len(n.tableCells)-1]
		}
		n.hardLineBreak()
	case tagRowBreak:
		n.setCurCellOpen(false)
		n.hardLineBreak()
	case tagCellOpen:
		if n.curCellOpen() {
			n.pendingCells++
		}
		n.setCurCellOpen(true)
	case tagCellClose:
		n.closeCurrentCell()
	case tagCellSelfClose:
		n.closeCurrentCell()
		n.pendingCells++
	}
}

func (n *xmlTextNormalizer) consumeAngleBracket(txt string, i int) int {
	rem := txt[i:]
	if strings.HasPrefix(rem, "<!--") {
		end := strings.Index(rem[4:], "-->")
		if end < 0 {
			n.space()
			return i + 4
		}
		return i + 4 + end + 3
	}
	if hasPrefixFoldASCII(rem, "<![CDATA[") {
		cdataStart := i + len("<![CDATA[")
		end := strings.Index(txt[cdataStart:], "]]>")
		if end < 0 {
			n.emitTextRunes(txt[cdataStart:])
			return len(txt)
		}
		n.emitTextRunes(txt[cdataStart : cdataStart+end])
		return cdataStart + end + 3
	}
	tagEnd := findXMLTagEnd(txt, i)
	if tagEnd < 0 {
		n.writeVisible('<')
		return i + 1
	}
	n.applyTagToken(classifyXMLTag(txt[i+1 : tagEnd]))
	return tagEnd + 1
}

type xmlEntity struct {
	prefix string
	kind   byte
	ch     rune
}

var xmlEntities = []xmlEntity{
	{prefix: "&cr;", kind: 'n'},
	{prefix: "&nbsp;", kind: 's'},
	{prefix: "&amp;", kind: 'r', ch: '&'},
	{prefix: "&lt;", kind: 'r', ch: '<'},
	{prefix: "&gt;", kind: 'r', ch: '>'},
	{prefix: "&quot;", kind: 'r', ch: '"'},
	{prefix: "&apos;", kind: 'r', ch: '\''},
}

func (n *xmlTextNormalizer) consumeEntity(rem string) int {
	for _, ent := range xmlEntities {
		if !hasPrefixFoldASCII(rem, ent.prefix) {
			continue
		}
		switch ent.kind {
		case 'n':
			n.lineBreak()
		case 's':
			n.space()
		default:
			n.writeVisible(ent.ch)
		}
		return len(ent.prefix)
	}
	return 0
}

func NormalizeXMLToText(raw []byte) string {
	txt := DecodeKoreanXML(raw)
	var n xmlTextNormalizer
	n.out.Grow(len(txt))
	for i := 0; i < len(txt); {
		if txt[i] == '<' {
			i = n.consumeAngleBracket(txt, i)
			continue
		}
		if txt[i] == '&' {
			if adv := n.consumeEntity(txt[i:]); adv > 0 {
				i += adv
				continue
			}
		}
		r, width := utf8.DecodeRuneInString(txt[i:])
		i += width
		n.emitRune(r)
	}
	return n.out.String()
}
