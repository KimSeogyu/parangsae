package opendart

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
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

var reDARTYMD = regexp.MustCompile(`(\d{4})\s*(?:년|[-./])\s*(\d{1,2})\s*(?:월|[-./])\s*(\d{1,2})\s*일?`)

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

func parseCorpCodesZipBytes(rawZip []byte) (map[string]CorpEntry, error) {
	zr, err := zip.NewReader(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil {
		return nil, err
	}
	if len(zr.File) == 0 {
		return nil, fmt.Errorf("opendart: empty corpCode zip")
	}
	var target *zip.File
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if target == nil || strings.HasSuffix(strings.ToLower(f.Name), ".xml") {
			target = f
			if strings.HasSuffix(strings.ToLower(f.Name), ".xml") {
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
	rc, err := target.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	cr := &cappedReader{r: rc, rem: MaxZipUncompressedBytes}
	dec := xml.NewDecoder(cr)
	out := make(map[string]CorpEntry)
	type xmlItem struct {
		CorpCode   string `xml:"corp_code"`
		CorpName   string `xml:"corp_name"`
		StockCode  string `xml:"stock_code"`
		ModifyDate string `xml:"modify_date"`
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if cr.over {
				return nil, ErrResponseTooLarge
			}
			if errors.Is(err, zip.ErrFormat) {
				return nil, fmt.Errorf("%w: %w", ErrResponseTooLarge, err)
			}
			return nil, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "list" {
			continue
		}
		var item xmlItem
		if err := dec.DecodeElement(&item, &se); err != nil {
			if cr.over {
				return nil, ErrResponseTooLarge
			}
			if errors.Is(err, zip.ErrFormat) {
				return nil, fmt.Errorf("%w: %w", ErrResponseTooLarge, err)
			}
			return nil, err
		}
		stockCode := strings.TrimSpace(item.StockCode)
		if stockCode == "" {
			continue
		}
		if err := ValidateKRXSymbol(stockCode); err != nil {
			continue
		}
		corpCode := strings.TrimSpace(item.CorpCode)
		if err := ValidateCorpCode(corpCode); err != nil {
			return nil, err
		}
		var modDate timeline.Date
		modStr := strings.TrimSpace(item.ModifyDate)
		if modStr != "" {
			dt, err := timeline.ParseDate(modStr)
			if err != nil {
				return nil, err
			}
			modDate = dt
		}
		entry := CorpEntry{
			CorpCode:   corpCode,
			CorpName:   strings.TrimSpace(item.CorpName),
			StockCode:  stockCode,
			ModifyDate: modDate,
		}
		if prev, exists := out[stockCode]; !exists ||
			entry.ModifyDate.After(prev.ModifyDate) ||
			(entry.ModifyDate == prev.ModifyDate && entry.CorpCode > prev.CorpCode) {
			out[stockCode] = entry
		}
	}
	return out, nil
}

func (c *Client) FetchCorpCodesCached(ctx context.Context, cacheDir string) (map[string]CorpEntry, error) {
	var dst string
	if cacheDir != "" {
		dst = filepath.Join(cacheDir, "corpCode.zip")
		if info, err := os.Stat(dst); err == nil && info.Mode().IsRegular() && info.Size() <= MaxZipDownloadBytes {
			if time.Since(info.ModTime()) < 24*time.Hour {
				if b, err := os.ReadFile(dst); err == nil && IsValidZipBytes(b) {
					if entries, err := parseCorpCodesZipBytes(b); err == nil {
						return entries, nil
					}
				}
			}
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

func parseOpenDARTInt(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" {
		return 0, false
	}
	cleaned := strings.ReplaceAll(s, ",", "")
	if cleaned == "" {
		return 0, false
	}
	for i := 0; i < len(cleaned); i++ {
		if cleaned[i] < '0' || cleaned[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(cleaned, 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

func parseOpenDARTRatioTicks(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "-" {
		return 0, false
	}
	s = strings.ReplaceAll(s, ",", "")
	if dot := strings.IndexByte(s, '.'); dot >= 0 && len(s)-(dot+1) > 8 {
		s = s[:dot+1+8]
	}
	ticks, err := fixed.ParseDecimal(s)
	if err != nil || ticks <= 0 {
		return 0, false
	}
	return ticks, true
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

type dartCorpActionCandidate struct {
	groupKey string
	event    CorpActionEvent
}

func dedupCorpActionCandidates(cands []dartCorpActionCandidate) []CorpActionEvent {
	byGroup := make(map[string]CorpActionEvent, len(cands))
	for _, c := range cands {
		prev, exists := byGroup[c.groupKey]
		if !exists || c.event.RceptNo > prev.RceptNo {
			byGroup[c.groupKey] = c.event
		}
	}
	type effKey struct {
		kind CorpActionKind
		date int
	}
	byEff := make(map[effKey]CorpActionEvent, len(byGroup))
	for _, ev := range byGroup {
		k := effKey{kind: ev.Kind, date: ev.EffectiveDate.Int()}
		prev, exists := byEff[k]
		if !exists || ev.RceptNo > prev.RceptNo {
			byEff[k] = ev
		}
	}
	out := make([]CorpActionEvent, 0, len(byEff))
	for _, ev := range byEff {
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EffectiveDate.Int() != out[j].EffectiveDate.Int() {
			return out[i].EffectiveDate.Int() < out[j].EffectiveDate.Int()
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].RceptNo < out[j].RceptNo
	})
	return out
}

func (c *Client) fetchDS005Raw(ctx context.Context, endpoint, corpCode, bgnDe, endDe string) ([]byte, bool, error) {
	q := url.Values{}
	q.Set("crtfc_key", c.key)
	q.Set("corp_code", corpCode)
	q.Set("bgn_de", bgnDe)
	q.Set("end_de", endDe)
	statusCode, body, err := c.getBounded(ctx, endpoint, q, MaxJSONResponseBytes)
	if err != nil {
		return nil, false, err
	}
	if statusCode != http.StatusOK {
		return nil, false, c.scrub(fmt.Errorf("opendart %s status=%d", endpoint, statusCode))
	}
	var env struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, false, c.scrub(err)
	}
	if env.Status == "013" {
		return nil, true, nil
	}
	if env.Status != "" && env.Status != "000" {
		return nil, false, c.scrub(fmt.Errorf("opendart %s: status=%s message=%s", endpoint, env.Status, env.Message))
	}
	return body, false, nil
}

func groupKeyForRow(kind CorpActionKind, bdddRaw string, effDate timeline.Date) string {
	if bddd, ok := parseOpenDARTDate(bdddRaw); ok {
		return fmt.Sprintf("%d:bddd:%s", kind, bddd.Compact())
	}
	return fmt.Sprintf("%d:eff:%s", kind, effDate.Compact())
}

func (c *Client) FetchCorpActions(ctx context.Context, corpCode, stockCode string, fromDate, toDate timeline.Date) ([]CorpActionEvent, error) {
	if err := ValidateCorpCode(corpCode); err != nil {
		return nil, err
	}
	if err := ValidateKRXSymbol(stockCode); err != nil {
		return nil, err
	}
	if fromDate.IsZero() || toDate.IsZero() || fromDate.After(toDate) {
		return nil, fmt.Errorf("opendart: invalid date range %s..%s", fromDate.ISO(), toDate.ISO())
	}
	bgnDe := fromDate.Compact()
	endDe := toDate.Compact()
	var cands []dartCorpActionCandidate

	if body, empty, err := c.fetchDS005Raw(ctx, "/api/fricDecsn.json", corpCode, bgnDe, endDe); err != nil {
		return nil, err
	} else if !empty {
		var resp struct {
			List []struct {
				RceptNo         string `json:"rcept_no"`
				RceptDt         string `json:"rcept_dt"`
				NstkOstkCnt     string `json:"nstk_ostk_cnt"`
				BficTisstkOstk  string `json:"bfic_tisstk_ostk"`
				NstkAsstd       string `json:"nstk_asstd"`
				NstkAscntPsOstk string `json:"nstk_ascnt_ps_ostk"`
				Bddd            string `json:"bddd"`
			} `json:"list"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, c.scrub(err)
		}
		for _, row := range resp.List {
			rceptDate, err := parseRceptDate(strings.TrimSpace(row.RceptNo), row.RceptDt)
			if err != nil {
				return nil, err
			}
			recDate, ok := parseOpenDARTDate(row.NstkAsstd)
			if !ok {
				continue
			}
			effDate := instrument.KRXExRightsDate(recDate)
			var num, den int64
			oldShares, okOld := parseOpenDARTInt(row.BficTisstkOstk)
			bonusShares, okBonus := parseOpenDARTInt(row.NstkOstkCnt)
			if okOld && okBonus {
				sum, err := fixed.CheckedAdd(oldShares, bonusShares)
				if err != nil {
					return nil, err
				}
				num = sum
				den = oldShares
			} else if ratioTicks, okRatio := parseOpenDARTRatioTicks(row.NstkAscntPsOstk); okRatio {
				sum, err := fixed.CheckedAdd(fixed.Scale, ratioTicks)
				if err != nil {
					return nil, err
				}
				num = sum
				den = fixed.Scale
			} else {
				continue
			}
			cands = append(cands, dartCorpActionCandidate{
				groupKey: groupKeyForRow(ActionSplit, row.Bddd, effDate),
				event: CorpActionEvent{
					RceptNo:       strings.TrimSpace(row.RceptNo),
					RceptDate:     rceptDate,
					CorpCode:      corpCode,
					StockCode:     stockCode,
					Kind:          ActionSplit,
					EffectiveDate: effDate,
					Num:           num,
					Den:           den,
				},
			})
		}
	}

	if body, empty, err := c.fetchDS005Raw(ctx, "/api/crDecsn.json", corpCode, bgnDe, endDe); err != nil {
		return nil, err
	} else if !empty {
		var resp struct {
			List []struct {
				RceptNo        string `json:"rcept_no"`
				RceptDt        string `json:"rcept_dt"`
				BfcrTisstkOstk string `json:"bfcr_tisstk_ostk"`
				AtcrTisstkOstk string `json:"atcr_tisstk_ostk"`
				CrStd          string `json:"cr_std"`
				Bddd           string `json:"bddd"`
			} `json:"list"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, c.scrub(err)
		}
		for _, row := range resp.List {
			rceptDate, err := parseRceptDate(strings.TrimSpace(row.RceptNo), row.RceptDt)
			if err != nil {
				return nil, err
			}
			effDate, ok := parseOpenDARTDate(row.CrStd)
			if !ok {
				continue
			}
			beforeShares, okBefore := parseOpenDARTInt(row.BfcrTisstkOstk)
			afterShares, okAfter := parseOpenDARTInt(row.AtcrTisstkOstk)
			if !okBefore || !okAfter || beforeShares == afterShares {
				continue
			}
			cands = append(cands, dartCorpActionCandidate{
				groupKey: groupKeyForRow(ActionSplit, row.Bddd, effDate),
				event: CorpActionEvent{
					RceptNo:       strings.TrimSpace(row.RceptNo),
					RceptDate:     rceptDate,
					CorpCode:      corpCode,
					StockCode:     stockCode,
					Kind:          ActionSplit,
					EffectiveDate: effDate,
					Num:           afterShares,
					Den:           beforeShares,
				},
			})
		}
	}

	if body, empty, err := c.fetchDS005Raw(ctx, "/api/piicDecsn.json", corpCode, bgnDe, endDe); err != nil {
		return nil, err
	} else if !empty {
		var resp struct {
			List []struct {
				RceptNo          string `json:"rcept_no"`
				RceptDt          string `json:"rcept_dt"`
				IcMthn           string `json:"ic_mthn"`
				NstkOstkCnt      string `json:"nstk_ostk_cnt"`
				BficTisstkOstk   string `json:"bfic_tisstk_ostk"`
				NstkAsstd        string `json:"nstk_asstd"`
				NstkAscntPsOstk  string `json:"nstk_ascnt_ps_ostk"`
				DfnIssuPrcOstk   string `json:"dfn_issu_prc_ostk"`
				NstkIssuPrcOstk  string `json:"nstk_issu_prc_ostk"`
				PlandIssuPrcOstk string `json:"pland_issu_prc_ostk"`
				IssuPrcOstk      string `json:"issu_prc_ostk"`
				Bddd             string `json:"bddd"`
			} `json:"list"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, c.scrub(err)
		}
		for _, row := range resp.List {
			rceptDate, err := parseRceptDate(strings.TrimSpace(row.RceptNo), row.RceptDt)
			if err != nil {
				return nil, err
			}
			mth := strings.ReplaceAll(row.IcMthn, " ", "")
			if strings.Contains(mth, "제3자") {
				continue
			}
			if strings.Contains(mth, "일반공모") && !strings.Contains(mth, "주주") {
				continue
			}
			recDate, ok := parseOpenDARTDate(row.NstkAsstd)
			if !ok {
				continue
			}
			effDate := instrument.KRXExRightsDate(recDate)
			var num, den int64
			oldShares, okOld := parseOpenDARTInt(row.BficTisstkOstk)
			newShares, okNew := parseOpenDARTInt(row.NstkOstkCnt)
			if okOld && okNew {
				num = newShares
				den = oldShares
			} else if ratioTicks, okRatio := parseOpenDARTRatioTicks(row.NstkAscntPsOstk); okRatio {
				num = ratioTicks
				den = fixed.Scale
			} else {
				continue
			}
			var issuePx fixed.Price
			for _, rawPx := range []string{row.DfnIssuPrcOstk, row.NstkIssuPrcOstk, row.PlandIssuPrcOstk, row.IssuPrcOstk} {
				if won, ok := parseOpenDARTInt(rawPx); ok {
					px, err := fixed.PriceFromInt(won)
					if err != nil {
						return nil, err
					}
					issuePx = px
					break
				}
			}
			cands = append(cands, dartCorpActionCandidate{
				groupKey: groupKeyForRow(ActionRightsIssue, row.Bddd, effDate),
				event: CorpActionEvent{
					RceptNo:       strings.TrimSpace(row.RceptNo),
					RceptDate:     rceptDate,
					CorpCode:      corpCode,
					StockCode:     stockCode,
					Kind:          ActionRightsIssue,
					EffectiveDate: effDate,
					Num:           num,
					Den:           den,
					CashPerShare:  issuePx,
				},
			})
		}
	}

	return dedupCorpActionCandidates(cands), nil
}
