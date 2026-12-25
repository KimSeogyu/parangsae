package opendart

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func krxCalendar() spec.Calendar {
	cal, _ := spec.CalendarByName("KRX")
	return cal
}

type CorpActionsRequest struct {
	CorpCode  string
	StockCode string
	FromDate  timeline.Date
	ToDate    timeline.Date
}

type ds005Query struct {
	endpoint string
	corpCode string
	bgnDe    string
	endDe    string
}

func (c *Client) fetchDS005Raw(ctx context.Context, dq ds005Query) ([]byte, bool, error) {
	q := url.Values{}
	q.Set("corp_code", dq.corpCode)
	q.Set("bgn_de", dq.bgnDe)
	q.Set("end_de", dq.endDe)
	return c.fetchJSONRaw(ctx, dq.endpoint, q)
}

func (c *Client) fetchCorpMajorIssuePage(ctx context.Context, dq ds005Query, page int) (*ListResp, bool, error) {
	q := url.Values{}
	q.Set("crtfc_key", c.key)
	q.Set("corp_code", dq.corpCode)
	q.Set("bgn_de", dq.bgnDe)
	q.Set("end_de", dq.endDe)
	q.Set("pblntf_ty", "B")
	q.Set("last_reprt_at", "N")
	q.Set("page_no", fmt.Sprintf("%d", page))
	q.Set("page_count", "100")
	statusCode, body, err := c.getBounded(ctx, "/api/list.json", q, MaxJSONResponseBytes)
	if err != nil {
		return nil, false, err
	}
	if statusCode != http.StatusOK {
		return nil, false, c.scrub(fmt.Errorf("opendart list status=%d", statusCode))
	}
	var out ListResp
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, false, c.scrub(err)
	}
	if out.Status == "013" {
		return nil, true, nil
	}
	if out.Status != "" && out.Status != "000" {
		return nil, false, c.scrub(fmt.Errorf("opendart: status=%s message=%s", out.Status, out.Message))
	}
	return &out, len(out.List) == 0, nil
}

func (c *Client) fetchCorpMajorIssueList(ctx context.Context, corpCode, bgnDe, endDe string) ([]ListItem, error) {
	dq := ds005Query{corpCode: corpCode, bgnDe: bgnDe, endDe: endDe}
	all := make([]ListItem, 0)
	seenRcept := make(map[string]bool)
	for page := 1; ; page++ {
		out, empty, err := c.fetchCorpMajorIssuePage(ctx, dq, page)
		if err != nil {
			return nil, err
		}
		if empty {
			return all, nil
		}
		var addedUnseen int
		all, addedUnseen = appendUniqueListItems(all, out.List, seenRcept, nil)
		if (page > 1 && addedUnseen == 0) || page >= out.TotalPage {
			return all, nil
		}
		if page >= maxListPages {
			return nil, c.scrub(fmt.Errorf("opendart: list pagination exceeded %d pages (total_page=%d)", maxListPages, out.TotalPage))
		}
	}
}

func (c *Client) fetchDocumentPlainText(ctx context.Context, rceptNo string) (string, error) {
	if err := ValidateRceptNo(rceptNo); err != nil {
		return "", err
	}
	q := url.Values{}
	q.Set("crtfc_key", c.key)
	q.Set("rcept_no", rceptNo)
	statusCode, body, err := c.getBounded(ctx, "/api/document.xml", q, MaxZipDownloadBytes)
	if err != nil {
		return "", err
	}
	if statusCode == http.StatusOK && !IsValidZipBytes(body) && bytes.Contains(body, []byte("<status>014</status>")) {
		return "", fmt.Errorf("%w: %s", ErrDocumentNotFound, rceptNo)
	}
	if statusCode != http.StatusOK || !IsValidZipBytes(body) {
		return "", c.scrub(fmt.Errorf("opendart document %s invalid zip (status=%d len=%d)", rceptNo, statusCode, len(body)))
	}
	txt, err := readZipBytesPlainText(body, rceptNo+".zip")
	if err != nil {
		return "", c.scrub(err)
	}
	return txt, nil
}

type fricRow struct {
	RceptNo         string `json:"rcept_no"`
	RceptDt         string `json:"rcept_dt"`
	NstkOstkCnt     string `json:"nstk_ostk_cnt"`
	NstkEstkCnt     string `json:"nstk_estk_cnt"`
	BficTisstkOstk  string `json:"bfic_tisstk_ostk"`
	NstkAsstd       string `json:"nstk_asstd"`
	NstkAscntPsOstk string `json:"nstk_ascnt_ps_ostk"`
	Bddd            string `json:"bddd"`
}

func computeFricRatio(hasBoth bool, oldShares, bonusShares int64, ratio fixed.Int128) (int64, int64, error) {
	if hasBoth {
		sum, err := fixed.CheckedAddInt64(oldShares, bonusShares)
		if err != nil {
			return 0, 0, err
		}
		return sum, oldShares, nil
	}
	sum, err := fixed.ScaleInt128.Add(ratio)
	if err != nil {
		return 0, 0, err
	}
	return reduceRatio128(sum, fixed.ScaleInt128)
}

func exRightsDateIfValid(raw string) (timeline.Date, bool) {
	recDate, ok := parseOpenDARTDate(raw)
	if !ok {
		return timeline.Date{}, false
	}
	return krxCalendar().ExRightsDate(recDate), true
}

func parseFricCandidate(req CorpActionsRequest, row fricRow) (dartCorpActionCandidate, bool, error) {
	rceptNo := strings.TrimSpace(row.RceptNo)
	rceptDate, err := parseRceptDate(rceptNo, row.RceptDt)
	if err != nil {
		return dartCorpActionCandidate{}, false, err
	}
	bddd, hasBddd := parseOpenDARTDate(row.Bddd)
	effDate, okDate := exRightsDateIfValid(row.NstkAsstd)
	oldShares, okOld := parseOpenDARTInt(row.BficTisstkOstk)
	bonusShares, okBonus := parseOpenDARTInt(row.NstkOstkCnt)
	_, okPref := parseOpenDARTInt(row.NstkEstkCnt)
	ratio, okRatio := parseOpenDARTRatio(row.NstkAscntPsOstk)
	hasBoth := okOld && okBonus
	useRatio := !hasBoth && !isExplicitZeroNumeric(row.NstkOstkCnt) && !isExplicitZeroNumeric(row.BficTisstkOstk) && okRatio
	ev := CorpActionEvent{
		RceptNo: rceptNo, RceptDate: rceptDate, CorpCode: req.CorpCode,
		StockCode: req.StockCode, Kind: ActionSplit, EffectiveDate: effDate,
	}
	if !okDate || (!hasBoth && !useRatio) {
		if !okBonus && !useRatio && okPref {
			return dartCorpActionCandidate{}, false, nil
		}
		return dartCorpActionCandidate{source: sourceFric, bddd: bddd, hasBddd: hasBddd, preShares: oldShares, withdrawn: true, event: ev}, true, nil
	}
	num, den, err := computeFricRatio(hasBoth, oldShares, bonusShares, ratio)
	if err != nil {
		return dartCorpActionCandidate{}, false, err
	}
	ev.Num, ev.Den = num, den
	return dartCorpActionCandidate{source: sourceFric, bddd: bddd, hasBddd: hasBddd, preShares: oldShares, event: ev}, true, nil
}

func (c *Client) fetchFricCandidates(ctx context.Context, req CorpActionsRequest, bgnDe, endDe string) ([]dartCorpActionCandidate, error) {
	body, empty, err := c.fetchDS005Raw(ctx, ds005Query{endpoint: "/api/fricDecsn.json", corpCode: req.CorpCode, bgnDe: bgnDe, endDe: endDe})
	if err != nil || empty {
		return nil, err
	}
	var resp struct {
		List []fricRow `json:"list"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, c.scrub(err)
	}
	out := make([]dartCorpActionCandidate, 0, len(resp.List))
	for _, row := range resp.List {
		cand, ok, err := parseFricCandidate(req, row)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, cand)
		}
	}
	return out, nil
}

type crRow struct {
	RceptNo        string `json:"rcept_no"`
	RceptDt        string `json:"rcept_dt"`
	BfcrTisstkOstk string `json:"bfcr_tisstk_ostk"`
	AtcrTisstkOstk string `json:"atcr_tisstk_ostk"`
	BfcrTisstkEstk string `json:"bfcr_tisstk_estk"`
	AtcrTisstkEstk string `json:"atcr_tisstk_estk"`
	CrStd          string `json:"cr_std"`
	CrMth          string `json:"cr_mth"`
	CrRs           string `json:"cr_rs"`
	CrscNstklstprd string `json:"crsc_nstklstprd"`
	Bddd           string `json:"bddd"`
}

func parseCrCandidate(req CorpActionsRequest, row crRow) (dartCorpActionCandidate, bool, error) {
	rceptNo := strings.TrimSpace(row.RceptNo)
	rceptDate, err := parseRceptDate(rceptNo, row.RceptDt)
	if err != nil {
		return dartCorpActionCandidate{}, false, err
	}
	method := classifyCapitalReduction(row.CrMth, row.CrRs)
	if method == reductionTreasuryCancellation {
		return dartCorpActionCandidate{}, false, nil
	}
	bddd, hasBddd := parseOpenDARTDate(row.Bddd)
	effDate, okDate := capitalReductionEffectiveDate(row)
	common := parseShareCountChange(row.BfcrTisstkOstk, row.AtcrTisstkOstk)
	preferred := parseShareCountChange(row.BfcrTisstkEstk, row.AtcrTisstkEstk)
	cand := dartCorpActionCandidate{
		source: sourceCr, bddd: bddd, hasBddd: hasBddd, preShares: common.before,
		event: CorpActionEvent{
			RceptNo: rceptNo, RceptDate: rceptDate, CorpCode: req.CorpCode,
			StockCode: req.StockCode, Kind: ActionSplit, EffectiveDate: effDate,
		},
	}
	switch {
	case common.changes() && method == reductionUnsupported:
		cand.unsupported = unsupportedCapitalReduction(cand.event, row)
	case common.changes() && okDate:
		cand.event.Num, cand.event.Den = common.after, common.before
	case okDate && common.stated && preferred.changes():
		return dartCorpActionCandidate{}, false, nil
	default:
		cand.withdrawn = true
		cand.blanked = row.blanksEveryShareCount()
	}
	return cand, true, nil
}

func (c *Client) fetchCrCandidates(ctx context.Context, req CorpActionsRequest, bgnDe, endDe string) ([]dartCorpActionCandidate, error) {
	body, empty, err := c.fetchDS005Raw(ctx, ds005Query{endpoint: "/api/crDecsn.json", corpCode: req.CorpCode, bgnDe: bgnDe, endDe: endDe})
	if err != nil || empty {
		return nil, err
	}
	var resp struct {
		List []crRow `json:"list"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, c.scrub(err)
	}
	out := make([]dartCorpActionCandidate, 0, len(resp.List))
	for _, row := range resp.List {
		cand, ok, err := parseCrCandidate(req, row)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, cand)
		}
	}
	return out, nil
}
