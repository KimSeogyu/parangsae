package opendart

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type piicRow struct {
	RceptNo          string `json:"rcept_no"`
	RceptDt          string `json:"rcept_dt"`
	IcMthn           string `json:"ic_mthn"`
	NstkOstkCnt      string `json:"nstk_ostk_cnt"`
	NstkEstkCnt      string `json:"nstk_estk_cnt"`
	BficTisstkOstk   string `json:"bfic_tisstk_ostk"`
	NstkAsstd        string `json:"nstk_asstd"`
	NstkAscntPsOstk  string `json:"nstk_ascnt_ps_ostk"`
	DfnIssuPrcOstk   string `json:"dfn_issu_prc_ostk"`
	NstkIssuPrcOstk  string `json:"nstk_issu_prc_ostk"`
	PlandIssuPrcOstk string `json:"pland_issu_prc_ostk"`
	IssuPrcOstk      string `json:"issu_prc_ostk"`
	Bddd             string `json:"bddd"`
}

func isExcludedRightsMethod(icMthn string) bool {
	mth := strings.ReplaceAll(icMthn, " ", "")
	if strings.Contains(mth, "제3자") {
		return true
	}
	return strings.Contains(mth, "일반공모") && !strings.Contains(mth, "주주")
}

func firstValidIssuePrice(candidates []string) (fixed.Int128, error) {
	for _, rawPx := range candidates {
		won, ok := parseOpenDARTInt(rawPx)
		if !ok {
			continue
		}
		px, err := fixed.Int128FromInt(won)
		if err != nil {
			return fixed.Int128{}, err
		}
		return px, nil
	}
	return fixed.Int128{}, nil
}

func resolvePiicRatio(hasBoth bool, newShares, oldShares int64, ratio fixed.Int128) (int64, int64, error) {
	if hasBoth {
		return newShares, oldShares, nil
	}
	return reduceRatio128(ratio, fixed.ScaleInt128)
}

func parsePiicCandidate(req CorpActionsRequest, row piicRow) (dartCorpActionCandidate, bool, error) {
	rceptNo := strings.TrimSpace(row.RceptNo)
	rceptDate, err := parseRceptDate(rceptNo, row.RceptDt)
	if err != nil || isExcludedRightsMethod(row.IcMthn) {
		return dartCorpActionCandidate{}, false, err
	}
	bddd, hasBddd := parseOpenDARTDate(row.Bddd)
	effDate, okDate := exRightsDateIfValid(row.NstkAsstd)
	oldShares, okOld := parseOpenDARTInt(row.BficTisstkOstk)
	newShares, okNew := parseOpenDARTInt(row.NstkOstkCnt)
	_, okPref := parseOpenDARTInt(row.NstkEstkCnt)
	ratio, okRatio := parseOpenDARTRatio(row.NstkAscntPsOstk)
	hasBoth := okOld && okNew
	useRatio := !hasBoth && !isExplicitZeroNumeric(row.NstkOstkCnt) && !isExplicitZeroNumeric(row.BficTisstkOstk) && okRatio
	ev := CorpActionEvent{
		RceptNo: rceptNo, RceptDate: rceptDate, CorpCode: req.CorpCode,
		StockCode: req.StockCode, Kind: ActionRightsIssue, EffectiveDate: effDate,
	}
	if !okDate || (!hasBoth && !useRatio) {
		if !okNew && !useRatio && okPref {
			return dartCorpActionCandidate{}, false, nil
		}
		return dartCorpActionCandidate{source: sourcePiic, bddd: bddd, hasBddd: hasBddd, preShares: oldShares, withdrawn: true, event: ev}, true, nil
	}
	ev.Num, ev.Den, err = resolvePiicRatio(hasBoth, newShares, oldShares, ratio)
	if err != nil {
		return dartCorpActionCandidate{}, false, err
	}
	issuePx, err := firstValidIssuePrice([]string{row.DfnIssuPrcOstk, row.NstkIssuPrcOstk, row.PlandIssuPrcOstk, row.IssuPrcOstk})
	if err != nil {
		return dartCorpActionCandidate{}, false, err
	}
	ev.CashPerShare = issuePx
	return dartCorpActionCandidate{source: sourcePiic, bddd: bddd, hasBddd: hasBddd, preShares: oldShares, event: ev}, true, nil
}

func (c *Client) fetchPiicCandidates(ctx context.Context, req CorpActionsRequest, bgnDe, endDe string) ([]dartCorpActionCandidate, error) {
	body, empty, err := c.fetchDS005Raw(ctx, ds005Query{endpoint: "/api/piicDecsn.json", corpCode: req.CorpCode, bgnDe: bgnDe, endDe: endDe})
	if err != nil || empty {
		return nil, err
	}
	var resp struct {
		List []piicRow `json:"list"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, c.scrub(err)
	}
	out := make([]dartCorpActionCandidate, 0, len(resp.List))
	for _, row := range resp.List {
		cand, ok, err := parsePiicCandidate(req, row)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, cand)
		}
	}
	return out, nil
}

func matchesCorpAndStock(it ListItem, corpCode, stockCode string) bool {
	if it.CorpCode != "" && strings.TrimSpace(it.CorpCode) != corpCode {
		return false
	}
	return it.StockCode == "" || strings.TrimSpace(it.StockCode) == stockCode
}

func markAmendedCandidates(cands []dartCorpActionCandidate, majorItems []ListItem, req CorpActionsRequest) {
	amendByRcept := make(map[string]bool)
	for _, it := range majorItems {
		if matchesCorpAndStock(it, req.CorpCode, req.StockCode) && isAmendmentReportTitle(it.ReportNm) {
			amendByRcept[strings.TrimSpace(it.RceptNo)] = true
		}
	}
	for i := range cands {
		if amendByRcept[cands[i].event.RceptNo] {
			cands[i].isAmend = true
		}
	}
}

func (c *Client) fetchMajorSplitCandidate(ctx context.Context, req CorpActionsRequest, it ListItem) (dartCorpActionCandidate, bool, error) {
	if !matchesCorpAndStock(it, req.CorpCode, req.StockCode) || !MatchesStockSplitTitle(it.ReportNm) {
		return dartCorpActionCandidate{}, false, nil
	}
	compactNm := stripInlineSpaces(it.ReportNm)
	if strings.Contains(compactNm, "첨부정정") {
		return dartCorpActionCandidate{}, false, nil
	}
	rceptNo := strings.TrimSpace(it.RceptNo)
	rceptDate, err := parseRceptDate(rceptNo, it.RceptDt)
	if err != nil {
		return dartCorpActionCandidate{}, false, err
	}
	plainText, docErr := c.fetchDocumentPlainText(ctx, rceptNo)
	if docErr != nil {
		if !errors.Is(docErr, ErrDocumentNotFound) {
			return dartCorpActionCandidate{}, false, docErr
		}
		if !strings.Contains(compactNm, "철회") && !strings.Contains(compactNm, "취소") {
			return dartCorpActionCandidate{}, false, nil
		}
		return dartCorpActionCandidate{
			source: sourceSplitDoc, isAmend: true, withdrawn: true,
			event: CorpActionEvent{RceptNo: rceptNo, RceptDate: rceptDate, CorpCode: req.CorpCode, StockCode: req.StockCode, Kind: ActionSplit},
		}, true, nil
	}
	cand, ok := parseStockSplitCandidate(StockSplitDocRequest{
		RceptNo: rceptNo, RceptDate: rceptDate, CorpCode: req.CorpCode,
		StockCode: req.StockCode, ReportNm: it.ReportNm, PlainText: plainText,
	})
	return cand, ok, nil
}

func (c *Client) FetchCorpActions(ctx context.Context, req CorpActionsRequest) ([]CorpActionEvent, error) {
	if err := ValidateCorpCode(req.CorpCode); err != nil {
		return nil, err
	}
	if err := ValidateKRXSymbol(req.StockCode); err != nil {
		return nil, err
	}
	if req.FromDate.IsZero() || req.ToDate.IsZero() || req.FromDate.After(req.ToDate) {
		return nil, fmt.Errorf("opendart: invalid date range %s..%s", req.FromDate.ISO(), req.ToDate.ISO())
	}
	bgnDe, endDe := req.FromDate.Compact(), req.ToDate.Compact()
	fric, err := c.fetchFricCandidates(ctx, req, bgnDe, endDe)
	if err != nil {
		return nil, err
	}
	cr, err := c.fetchCrCandidates(ctx, req, bgnDe, endDe)
	if err != nil {
		return nil, err
	}
	piic, err := c.fetchPiicCandidates(ctx, req, bgnDe, endDe)
	if err != nil {
		return nil, err
	}
	cands := append(append(fric, cr...), piic...)
	majorItems, err := c.fetchCorpMajorIssueList(ctx, req.CorpCode, bgnDe, endDe)
	if err != nil {
		return nil, err
	}
	markAmendedCandidates(cands, majorItems, req)
	for _, it := range majorItems {
		cand, ok, err := c.fetchMajorSplitCandidate(ctx, req, it)
		if err != nil {
			return nil, err
		}
		if ok {
			cands = append(cands, cand)
		}
	}
	return dedupCorpActionCandidates(cands)
}
