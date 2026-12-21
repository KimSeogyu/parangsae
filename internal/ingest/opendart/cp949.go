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

func ReadZipPlainText(zipPath string) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	if len(zr.File) == 0 {
		return "", fmt.Errorf("opendart: empty zip %s", zipPath)
	}
	var best *zip.File
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if best == nil || f.UncompressedSize64 > best.UncompressedSize64 {
			best = f
		}
	}
	if best == nil {
		return "", fmt.Errorf("opendart: empty zip %s", zipPath)
	}
	if best.UncompressedSize64 > uint64(MaxZipUncompressedBytes) {
		return "", fmt.Errorf("%w: zip entry %s uncompressed header %d > %d", ErrResponseTooLarge, best.Name, best.UncompressedSize64, MaxZipUncompressedBytes)
	}
	rc, err := best.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()
	raw, err := readBounded(rc, MaxZipUncompressedBytes)
	if err != nil {
		if errors.Is(err, zip.ErrFormat) {
			return "", fmt.Errorf("%w: zip entry %s exceeded declared uncompressed size: %w", ErrResponseTooLarge, best.Name, err)
		}
		return "", err
	}
	return NormalizeXMLToText(raw), nil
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
	if !closing && strings.EqualFold(name, "BR") {
		return '\n'
	}
	if closing {
		if strings.EqualFold(name, "TR") ||
			strings.EqualFold(name, "P") ||
			strings.EqualFold(name, "DIV") ||
			strings.EqualFold(name, "TITLE") ||
			strings.EqualFold(name, "SECTION") ||
			strings.EqualFold(name, "TABLE") {
			return '\n'
		}
		if strings.EqualFold(name, "TD") ||
			strings.EqualFold(name, "TH") ||
			strings.EqualFold(name, "TE") ||
			strings.EqualFold(name, "TU") {
			return ' '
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

	writeVisible := func(r rune) {
		if pendingNewline {
			out.WriteByte('\n')
			pendingNewline = false
			pendingSpace = false
		} else if pendingSpace {
			out.WriteByte(' ')
			pendingSpace = false
		}
		out.WriteRune(r)
		hasContent = true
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
			end := strings.IndexByte(txt[i+1:], '>')
			if end < 0 {
				break
			}
			sep := classifyXMLTag(txt[i+1 : i+1+end])
			if sep == '\n' {
				if hasContent {
					pendingNewline = true
					pendingSpace = false
				}
			} else if sep == ' ' {
				if hasContent && !pendingNewline {
					pendingSpace = true
				}
			}
			i += 1 + end + 1
			continue
		}
		if ch == '&' {
			rem := txt[i:]
			switch {
			case hasPrefixFoldASCII(rem, "&cr;"):
				if hasContent {
					pendingNewline = true
					pendingSpace = false
				}
				i += 4
				continue
			case hasPrefixFoldASCII(rem, "&nbsp;"):
				if hasContent && !pendingNewline {
					pendingSpace = true
				}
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
			if hasContent {
				pendingNewline = true
				pendingSpace = false
			}
			continue
		}
		if r == ' ' || r == '\t' || r == '\u00a0' || r == '\u3000' {
			if hasContent && !pendingNewline {
				pendingSpace = true
			}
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
