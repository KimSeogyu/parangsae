package opendart

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type CorpEntry struct {
	CorpCode   string
	CorpName   string
	StockCode  string
	ModifyDate timeline.Date
}

type CorpActionKind uint8

const (
	ActionSplit CorpActionKind = iota + 1
	ActionRightsIssue
	ActionDelist
)

type CorpActionEvent struct {
	RceptNo       string
	RceptDate     timeline.Date
	CorpCode      string
	StockCode     string
	Kind          CorpActionKind
	EffectiveDate timeline.Date
	Num           int64
	Den           int64
	CashPerShare  fixed.Price
}

func ResolveMarketFromFiling(corpCls, rm string) (instrument.Market, bool) {
	if strings.Contains(rm, "넥") {
		return 0, false
	}
	if strings.Contains(rm, "유") {
		return instrument.MarketKRXKOSPI, true
	}
	if strings.Contains(rm, "코") {
		return instrument.MarketKRXKOSDAQ, true
	}
	switch strings.TrimSpace(corpCls) {
	case "Y":
		return instrument.MarketKRXKOSPI, true
	case "K":
		return instrument.MarketKRXKOSDAQ, true
	default:
		return 0, false
	}
}

type cappedReader struct {
	r    io.Reader
	rem  int64
	over bool
}

func (cr *cappedReader) Read(p []byte) (int, error) {
	if cr.over {
		return 0, ErrResponseTooLarge
	}
	if int64(len(p)) > cr.rem+1 {
		p = p[:cr.rem+1]
	}
	n, err := cr.r.Read(p)
	cr.rem -= int64(n)
	if cr.rem < 0 {
		cr.over = true
		return 0, ErrResponseTooLarge
	}
	return n, err
}

type corpCodeXMLItem struct {
	CorpCode   string `xml:"corp_code"`
	CorpName   string `xml:"corp_name"`
	StockCode  string `xml:"stock_code"`
	ModifyDate string `xml:"modify_date"`
}

func pickCorpCodeZipEntry(files []*zip.File) (*zip.File, error) {
	if len(files) == 0 {
		return nil, fmt.Errorf("opendart: empty corpCode zip")
	}
	var target *zip.File
	for _, f := range files {
		if f.FileInfo().IsDir() {
			continue
		}
		isXML := strings.HasSuffix(strings.ToLower(f.Name), ".xml")
		if target == nil || isXML {
			target = f
			if isXML {
				break
			}
		}
	}
	if target == nil {
		return nil, fmt.Errorf("opendart: no xml entry in corpCode zip")
	}
	if target.UncompressedSize64 > uint64(MaxZipUncompressedBytes) {
		return nil, fmt.Errorf("%w: corpCode xml header %d > %d", ErrResponseTooLarge, target.UncompressedSize64, MaxZipUncompressedBytes)
	}
	return target, nil
}

func wrapCorpCodeDecodeErr(cr *cappedReader, err error) error {
	if cr.over {
		return ErrResponseTooLarge
	}
	if errors.Is(err, zip.ErrFormat) {
		return fmt.Errorf("%w: %w", ErrResponseTooLarge, err)
	}
	return err
}

func upsertCorpCodeItem(out map[string]CorpEntry, item corpCodeXMLItem) error {
	stockCode := strings.TrimSpace(item.StockCode)
	if stockCode == "" || ValidateKRXSymbol(stockCode) != nil {
		return nil
	}
	corpCode := strings.TrimSpace(item.CorpCode)
	if err := ValidateCorpCode(corpCode); err != nil {
		return err
	}
	var modDate timeline.Date
	if modStr := strings.TrimSpace(item.ModifyDate); modStr != "" {
		dt, err := timeline.ParseDate(modStr)
		if err != nil {
			return err
		}
		modDate = dt
	}
	entry := CorpEntry{
		CorpCode:   corpCode,
		CorpName:   strings.TrimSpace(item.CorpName),
		StockCode:  stockCode,
		ModifyDate: modDate,
	}
	prev, exists := out[stockCode]
	if !exists || entry.ModifyDate.After(prev.ModifyDate) || (entry.ModifyDate == prev.ModifyDate && entry.CorpCode > prev.CorpCode) {
		out[stockCode] = entry
	}
	return nil
}

func parseCorpCodesZipBytes(rawZip []byte) (map[string]CorpEntry, error) {
	zr, err := zip.NewReader(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		return nil, err
	}
	target, err := pickCorpCodeZipEntry(zr.File)
	if err != nil {
		return nil, err
	}
	rc, err := target.Open()
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()

	cr := &cappedReader{r: rc, rem: MaxZipUncompressedBytes}
	dec := xml.NewDecoder(cr)
	out := make(map[string]CorpEntry)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, wrapCorpCodeDecodeErr(cr, err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "list" {
			continue
		}
		var item corpCodeXMLItem
		if err := dec.DecodeElement(&item, &se); err != nil {
			return nil, wrapCorpCodeDecodeErr(cr, err)
		}
		if err := upsertCorpCodeItem(out, item); err != nil {
			return nil, err
		}
	}
}

func readCachedCorpCodes(dst string) (map[string]CorpEntry, bool) {
	info, err := os.Stat(dst)
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxZipDownloadBytes {
		return nil, false
	}
	if time.Since(info.ModTime()) >= 24*time.Hour {
		return nil, false
	}
	b, err := os.ReadFile(dst)
	if err != nil || !IsValidZipBytes(b) {
		return nil, false
	}
	entries, err := parseCorpCodesZipBytes(b)
	return entries, err == nil
}

func (c *Client) FetchCorpCodesCached(ctx context.Context, cacheDir string) (map[string]CorpEntry, error) {
	var dst string
	if cacheDir != "" {
		dst = filepath.Join(cacheDir, "corpCode.zip")
		if entries, ok := readCachedCorpCodes(dst); ok {
			return entries, nil
		}
	}
	q := url.Values{}
	q.Set("crtfc_key", c.key)
	statusCode, body, err := c.getBounded(ctx, "/api/corpCode.xml", q, MaxZipDownloadBytes)
	if err != nil {
		return nil, err
	}
	if statusCode != http.StatusOK || !IsValidZipBytes(body) {
		return nil, c.scrub(fmt.Errorf("opendart corpCode invalid zip (status=%d len=%d)", statusCode, len(body)))
	}
	entries, err := parseCorpCodesZipBytes(body)
	if err != nil {
		return nil, c.scrub(err)
	}
	if dst != "" {
		if err := forward.WriteFileAtomic(dst, body, 0o600); err != nil {
			return nil, c.scrub(err)
		}
	}
	return entries, nil
}
