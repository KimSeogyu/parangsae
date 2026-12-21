package opendart

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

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
		if b >= 0x81 && b <= 0xFE && i+1 < len(raw) {
			t := raw[i+1]
			if t >= 0x41 && t <= 0xFE && t != 0x7F {
				idx := int(b-0x81)*190 + int(t-0x41)
				if r := cp949Table[idx]; r != 0 {
					sb.WriteRune(rune(r))
					i += 2
					continue
				}
			}
		}
		sb.WriteRune(utf8.RuneError)
		i++
	}
	return sb.String()
}

func DecodeKoreanXML(raw []byte) string {
	headLen := 512
	if len(raw) < headLen {
		headLen = len(raw)
	}
	headLower := strings.ToLower(string(raw[:headLen]))
	isDeclaredCP949 := strings.Contains(headLower, "euc-kr") || strings.Contains(headLower, "ks_c_5601") || strings.Contains(headLower, "cp949")
	if utf8.Valid(raw) && !isDeclaredCP949 {
		return string(raw)
	}
	return DecodeCP949(raw)
}

func isMarkupZipEntry(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.HasSuffix(lower, ".xml") ||
		strings.HasSuffix(lower, ".htm") ||
		strings.HasSuffix(lower, ".html")
}

func hasNoExtensionZipEntry(name string) bool {
	s := strings.TrimSpace(name)
	if idx := strings.LastIndexAny(s, `/\`); idx >= 0 {
		s = s[idx+1:]
	}
	if s == "" {
		return false
	}
	dot := strings.LastIndexByte(s, '.')
	return dot <= 0
}

func readZipFilesPlainText(files []*zip.File, label string) (string, error) {
	if len(files) == 0 {
		return "", fmt.Errorf("opendart: empty zip %s", label)
	}
	var markupFiles []*zip.File
	var noExtFiles []*zip.File
	var allFiles []*zip.File
	for _, f := range files {
		if f.FileInfo().IsDir() {
			continue
		}
		allFiles = append(allFiles, f)
		if isMarkupZipEntry(f.Name) {
			markupFiles = append(markupFiles, f)
		} else if hasNoExtensionZipEntry(f.Name) {
			noExtFiles = append(noExtFiles, f)
		}
	}
	var selected []*zip.File
	switch {
	case len(markupFiles) > 0:
		selected = markupFiles
	case len(noExtFiles) > 0:
		selected = noExtFiles
	case len(allFiles) > 0:
		selected = allFiles
	default:
		return "", fmt.Errorf("opendart: empty zip %s", label)
	}

	rem := MaxZipUncompressedBytes
	parts := make([]string, 0, len(selected))
	for _, f := range selected {
		if f.UncompressedSize64 > uint64(rem) {
			return "", fmt.Errorf("%w: zip entry %s uncompressed header %d > %d", ErrResponseTooLarge, f.Name, f.UncompressedSize64, rem)
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		raw, readErr := readBounded(rc, rem)
		_ = rc.Close()
		if readErr != nil {
			if errors.Is(readErr, zip.ErrFormat) {
				return "", fmt.Errorf("%w: zip entry %s exceeded declared uncompressed size: %w", ErrResponseTooLarge, f.Name, readErr)
			}
			return "", readErr
		}
		rem -= int64(len(raw))
		norm := NormalizeXMLToText(raw)
		if norm != "" {
			parts = append(parts, norm)
		}
	}
	return strings.Join(parts, "\n"), nil
}

func readZipBytesPlainText(rawZip []byte, label string) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		return "", err
	}
	return readZipFilesPlainText(zr.File, label)
}

func ReadZipPlainText(zipPath string) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	return readZipFilesPlainText(zr.File, zipPath)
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

func classifyXMLTag(inner string) byte {
	s := strings.TrimLeft(inner, " \t\r\n")
	if s == "" || s[0] == '?' || s[0] == '!' {
		return 0
	}
	closing := false
	if s[0] == '/' {
		closing = true
		s = strings.TrimLeft(s[1:], " \t\r\n")
	}
	end := 0
	for end < len(s) {
		c := s[end]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			end++
		} else {
			break
		}
	}
	name := s[:end]
	if name == "" {
		return 0
	}
	selfClosing := !closing && strings.HasSuffix(strings.TrimRight(s, " \t\r\n"), "/")
	if !closing && strings.EqualFold(name, "BR") {
		return '\n'
	}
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
	if isCellTagName(name) {
		if closing {
			return tagCellClose
		}
		if selfClosing {
			return tagCellSelfClose
		}
		return tagCellOpen
	}
	if closing {
		if strings.EqualFold(name, "P") ||
			strings.EqualFold(name, "DIV") ||
			strings.EqualFold(name, "TITLE") ||
			strings.EqualFold(name, "SECTION") {
			return '\n'
		}
	}
	return 0
}

func NormalizeXMLToText(raw []byte) string {
	txt := DecodeKoreanXML(raw)
	var out strings.Builder
	out.Grow(len(txt))
	hasContent := false
	pendingSpace := false
	pendingNewline := false
	pendingCells := 0
	var tableCells []bool

	curCellOpen := func() bool {
		return len(tableCells) > 0 && tableCells[len(tableCells)-1]
	}
	setCurCellOpen := func(v bool) {
		if len(tableCells) == 0 {
			if v {
				tableCells = append(tableCells, true)
			}
			return
		}
		tableCells[len(tableCells)-1] = v
	}

	writeVisible := func(r rune) {
		if pendingNewline {
			out.WriteByte('\n')
		}
		if pendingCells > 0 {
			if hasContent && !pendingNewline {
				out.WriteByte(' ')
			}
			for k := 0; k < pendingCells; k++ {
				if k > 0 {
					out.WriteString(" |")
				} else {
					out.WriteByte('|')
				}
			}
			out.WriteByte(' ')
		} else if !pendingNewline && pendingSpace {
			out.WriteByte(' ')
		}
		pendingNewline = false
		pendingSpace = false
		pendingCells = 0
		out.WriteRune(r)
		hasContent = true
	}

	space := func() {
		if hasContent && !pendingNewline {
			pendingSpace = true
		}
	}

	hardLineBreak := func() {
		if !hasContent {
			pendingCells = 0
			return
		}
		pendingNewline = true
		pendingSpace = false
		pendingCells = 0
	}

	lineBreak := func() {
		if !hasContent {
			return
		}
		if curCellOpen() {
			space()
			return
		}
		pendingNewline = true
		pendingSpace = false
		pendingCells = 0
	}

	emitTextRunes := func(s string) {
		for _, r := range s {
			if r == '\n' || r == '\r' {
				lineBreak()
				continue
			}
			if r == ' ' || r == '\t' || r == '\u00a0' || r == '\u3000' {
				space()
				continue
			}
			writeVisible(r)
		}
	}

	for i := 0; i < len(txt); {
		ch := txt[i]
		if ch == '<' {
			if strings.HasPrefix(txt[i:], "<!--") {
				end := strings.Index(txt[i+4:], "-->")
				if end < 0 {
					break
				}
				i += 4 + end + 3
				continue
			}
			if hasPrefixFoldASCII(txt[i:], "<![CDATA[") {
				cdataStart := i + len("<![CDATA[")
				end := strings.Index(txt[cdataStart:], "]]>")
				if end < 0 {
					emitTextRunes(txt[cdataStart:])
					break
				}
				emitTextRunes(txt[cdataStart : cdataStart+end])
				i = cdataStart + end + 3
				continue
			}
			end := strings.IndexByte(txt[i+1:], '>')
			if end < 0 {
				break
			}
			switch classifyXMLTag(txt[i+1 : i+1+end]) {
			case '\n':
				lineBreak()
			case ' ':
				space()
			case tagTableOpen:
				tableCells = append(tableCells, false)
			case tagTableClose:
				if len(tableCells) > 0 {
					tableCells = tableCells[:len(tableCells)-1]
				}
				hardLineBreak()
			case tagRowBreak:
				setCurCellOpen(false)
				hardLineBreak()
			case tagCellOpen:
				if curCellOpen() {
					pendingCells++
				}
				setCurCellOpen(true)
			case tagCellClose:
				if curCellOpen() {
					setCurCellOpen(false)
					pendingCells++
				}
			case tagCellSelfClose:
				if curCellOpen() {
					setCurCellOpen(false)
					pendingCells++
				}
				pendingCells++
			}
			i += 1 + end + 1
			continue
		}
		if ch == '&' {
			rem := txt[i:]
			switch {
			case hasPrefixFoldASCII(rem, "&cr;"):
				lineBreak()
				i += 4
				continue
			case hasPrefixFoldASCII(rem, "&nbsp;"):
				space()
				i += 6
				continue
			case hasPrefixFoldASCII(rem, "&amp;"):
				writeVisible('&')
				i += 5
				continue
			case hasPrefixFoldASCII(rem, "&lt;"):
				writeVisible('<')
				i += 4
				continue
			case hasPrefixFoldASCII(rem, "&gt;"):
				writeVisible('>')
				i += 4
				continue
			case hasPrefixFoldASCII(rem, "&quot;"):
				writeVisible('"')
				i += 6
				continue
			case hasPrefixFoldASCII(rem, "&apos;"):
				writeVisible('\'')
				i += 6
				continue
			}
		}
		r, width := utf8.DecodeRuneInString(txt[i:])
		i += width
		if r == '\n' || r == '\r' {
			lineBreak()
			continue
		}
		if r == ' ' || r == '\t' || r == '\u00a0' || r == '\u3000' {
			space()
			continue
		}
		writeVisible(r)
	}
	return out.String()
}

func IsValidZipBytes(b []byte) bool {
	r, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	return err == nil && len(r.File) > 0
}
