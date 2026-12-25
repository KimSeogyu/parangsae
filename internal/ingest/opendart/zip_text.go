package opendart

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/venue/venuehttp"
)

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
	return strings.LastIndexByte(s, '.') <= 0
}

func selectZipEntries(files []*zip.File) []*zip.File {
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
	switch {
	case len(markupFiles) > 0:
		return markupFiles
	case len(noExtFiles) > 0:
		return noExtFiles
	default:
		return allFiles
	}
}

func readSingleZipEntry(f *zip.File, rem int64) ([]byte, error) {
	if f.UncompressedSize64 > uint64(rem) {
		return nil, fmt.Errorf("%w: zip entry %s uncompressed header %d > %d", ErrResponseTooLarge, f.Name, f.UncompressedSize64, rem)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	raw, readErr := venuehttp.ReadBounded(rc, rem, ErrResponseTooLarge)
	_ = rc.Close()
	if readErr != nil {
		if errors.Is(readErr, zip.ErrFormat) {
			return nil, fmt.Errorf("%w: zip entry %s exceeded declared uncompressed size: %w", ErrResponseTooLarge, f.Name, readErr)
		}
		return nil, readErr
	}
	return raw, nil
}

func readZipFilesPlainText(files []*zip.File, label string) (string, error) {
	if len(files) == 0 {
		return "", fmt.Errorf("opendart: empty zip %s", label)
	}
	selected := selectZipEntries(files)
	if len(selected) == 0 {
		return "", fmt.Errorf("opendart: empty zip %s", label)
	}
	rem := MaxZipUncompressedBytes
	parts := make([]string, 0, len(selected))
	for _, f := range selected {
		raw, err := readSingleZipEntry(f, rem)
		if err != nil {
			return "", err
		}
		rem -= int64(len(raw))
		if norm := NormalizeXMLToText(raw); norm != "" {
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
	defer func() { _ = zr.Close() }()
	return readZipFilesPlainText(zr.File, zipPath)
}

func IsValidZipBytes(b []byte) bool {
	r, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	return err == nil && len(r.File) > 0
}
