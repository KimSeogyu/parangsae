package opendart

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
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
		if best == nil || f.UncompressedSize64 > best.UncompressedSize64 {
			best = f
		}
	}
	rc, err := best.Open()
	if err != nil {
		return "", err
	}
	defer rc.Close()
	raw, err := io.ReadAll(rc)
	if err != nil {
		return "", err
	}
	return NormalizeXMLToText(raw), nil
}

func NormalizeXMLToText(raw []byte) string {
	txt := DecodeKoreanXML(raw)
	txt = strings.ReplaceAll(txt, "&cr;", "\n")
	txt = strings.ReplaceAll(txt, "&nbsp;", " ")
	txt = strings.ReplaceAll(txt, "&amp;", "&")
	var out strings.Builder
	out.Grow(len(txt))
	inTag := false
	lastSpace := false
	for _, r := range txt {
		if r == '<' {
			inTag = true
			if !lastSpace {
				out.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		if r == '>' {
			inTag = false
			continue
		}
		if inTag {
			continue
		}
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '\u00a0' || r == '\u3000' {
			if !lastSpace {
				out.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		out.WriteRune(r)
		lastSpace = false
	}
	return strings.TrimSpace(out.String())
}

func IsValidZipBytes(b []byte) bool {
	r, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	return err == nil && len(r.File) > 0
}
