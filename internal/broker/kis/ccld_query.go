package kis

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type ccldQuery struct {
	date          timeline.Date
	ccldDvsn      string
	brokerOrgNo   string
	brokerOrderID string
}

type kisDailyCcldResp struct {
	RtCd         string            `json:"rt_cd"`
	MsgCd        string            `json:"msg_cd"`
	Msg1         string            `json:"msg1"`
	CtxAreaFK100 string            `json:"ctx_area_fk100"`
	CtxAreaNK100 string            `json:"ctx_area_nk100"`
	Output1      []kisDailyCcldRow `json:"output1"`
}

func (c *Client) fetchDailyCcldPage(ctx context.Context, cq ccldQuery, trID string, cursor contCursor) (kisDailyCcldResp, http.Header, error) {
	dateCompact := cq.date.Compact()
	q := url.Values{}
	q.Set("CANO", c.cfg.AccountNo)
	q.Set("ACNT_PRDT_CD", c.cfg.ProdCode)
	q.Set("INQR_STRT_DT", dateCompact)
	q.Set("INQR_END_DT", dateCompact)
	q.Set("SLL_BUY_DVSN_CD", "00")
	q.Set("INQR_DVSN", "00")
	q.Set("PDNO", "")
	q.Set("CCLD_DVSN", cq.ccldDvsn)
	q.Set("ORD_GNO_BRNO", strings.TrimSpace(cq.brokerOrgNo))
	q.Set("ODNO", strings.TrimSpace(cq.brokerOrderID))
	q.Set("INQR_DVSN_3", "00")
	q.Set("INQR_DVSN_1", "")
	q.Set("CTX_AREA_FK100", cursor.fk100)
	q.Set("CTX_AREA_NK100", cursor.nk100)
	u := strings.TrimRight(c.cfg.BaseURL, "/") + "/uapi/domestic-stock/v1/trading/inquire-daily-ccld?" + q.Encode()
	res, err := c.getReadOnly(ctx, u, trID, cursor.trCont)
	if err != nil {
		return kisDailyCcldResp{}, nil, err
	}
	if res.statusCode != http.StatusOK || isRateLimitBody(res.body) {
		apiErr := c.apiErrorWithToken("daily_ccld", res)
		if isTransientStatus(res.statusCode, res.body) {
			return kisDailyCcldResp{}, nil, markTransient(apiErr)
		}
		return kisDailyCcldResp{}, nil, apiErr
	}
	var out kisDailyCcldResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return kisDailyCcldResp{}, nil, fmt.Errorf("%w: daily_ccld response is not valid JSON: %w", execution.ErrPayloadInvalid, err)
	}
	if out.RtCd != "0" {
		return kisDailyCcldResp{}, nil, c.apiErrorWithToken("daily_ccld", res)
	}
	return out, res.header, nil
}

func appendNewCcldPage(dst []kisDailyCcldRow, pageRows []kisDailyCcldRow, seenPrevPages map[kisDailyCcldRow]int) []kisDailyCcldRow {
	pageCounts := make(map[kisDailyCcldRow]int, len(pageRows))
	prevBudget := make(map[kisDailyCcldRow]int, len(seenPrevPages))
	for k, v := range seenPrevPages {
		prevBudget[k] = v
	}
	for _, rawRow := range pageRows {
		norm := normalizeDailyCcldRow(rawRow)
		if prevBudget[norm] > 0 {
			prevBudget[norm]--
			continue
		}
		dst = append(dst, rawRow)
		pageCounts[norm]++
	}
	for k, v := range pageCounts {
		seenPrevPages[k] += v
	}
	return dst
}

func (c *Client) fetchDailyCcld(ctx context.Context, cq ccldQuery) ([]kisDailyCcldRow, error) {
	if cq.date.IsZero() {
		cq.date = currentKSTDate()
	}
	trID := "VTTC8001R"
	if c.cfg.Mode == execution.ModeLive {
		trID = "TTTC8001R"
	}
	var rows []kisDailyCcldRow
	seenPrevPages := make(map[kisDailyCcldRow]int)
	cursor := contCursor{op: "daily_ccld"}
	for page := 0; page < maxContPages; page++ {
		out, hdr, err := c.fetchDailyCcldPage(ctx, cq, trID, cursor)
		if err != nil {
			return nil, err
		}
		rows = appendNewCcldPage(rows, out.Output1, seenPrevPages)
		done, err := cursor.advance(hdr, out.CtxAreaFK100, out.CtxAreaNK100, page)
		if err != nil {
			return nil, err
		}
		if done {
			return rows, nil
		}
	}
	return nil, fmt.Errorf("kis daily_ccld: exceeded max pagination pages (%d)", maxContPages)
}

func orderReportFromAggregated(clientOrderID, fallbackOrgNo string, agg aggregatedCcldOrder) execution.OrderReport {
	outOrg := agg.OrgNo
	if outOrg == "" {
		outOrg = fallbackOrgNo
	}
	return execution.OrderReport{
		ClientOrderID:   clientOrderID,
		BrokerOrgNo:     outOrg,
		BrokerOrderID:   agg.Odno,
		State:           agg.State,
		FilledQty:       agg.FilledQty,
		AvgFillPrice:    agg.AvgFillPrice,
		CumFillNotional: agg.CumFillNotional,
		Timestamp:       timeline.UtcMicros(time.Now().UTC().UnixMicro()),
	}
}

func (c *Client) QueryOrder(ctx context.Context, req execution.QueryOrderRequest) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.ClientOrderID) == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	targetOrdID := strings.TrimSpace(req.BrokerOrderID)
	targetOrgNo := strings.TrimSpace(req.BrokerOrgNo)
	effDate := req.Date
	if effDate.IsZero() {
		effDate = currentKSTDate()
	}
	rows, err := c.fetchOrderStatusRows(ctx, ccldQuery{date: effDate, ccldDvsn: "00", brokerOrgNo: targetOrgNo, brokerOrderID: targetOrdID})
	if err != nil {
		return execution.OrderReport{}, err
	}
	if targetOrdID == "" {
		if len(rows) == 0 {
			return execution.OrderReport{}, execution.ErrOrderNotFound
		}
		return execution.OrderReport{}, fmt.Errorf("%w: ambiguous order query with empty broker order id (%d rows)", ErrAPIRejected, len(rows))
	}
	aggregated, err := aggregateDailyCcldRows(rows)
	if err != nil {
		return execution.OrderReport{}, err
	}
	for _, agg := range aggregated {
		if agg.Odno != targetOrdID {
			continue
		}
		if targetOrgNo != "" && agg.OrgNo != "" && agg.OrgNo != targetOrgNo {
			continue
		}
		return orderReportFromAggregated(req.ClientOrderID, targetOrgNo, agg), nil
	}
	return execution.OrderReport{}, execution.ErrOrderNotFound
}

func matchUnattributedTimestamp(agg aggregatedCcldOrder, effDate timeline.Date, sentAt timeline.UtcMicros) (bool, bool, error) {
	rowDate := effDate
	if agg.OrdDt != "" {
		parsedDt, err := timeline.ParseDate(agg.OrdDt)
		if err != nil {
			return false, false, fmt.Errorf("%w: invalid ord_dt %q", execution.ErrPayloadInvalid, agg.OrdDt)
		}
		if parsedDt != timeline.DateFromKSTMicros(sentAt) {
			return false, false, nil
		}
		rowDate = parsedDt
	}
	if agg.OrdTmd == "" {
		return false, true, nil
	}
	ordUs, err := parseKSTOrderTimeMicros(rowDate, agg.OrdTmd)
	if err != nil {
		return false, false, err
	}
	inWindow := int64(ordUs) >= int64(sentAt)-unattributedSkewBeforeUs && int64(ordUs) <= int64(sentAt)+unattributedSkewAfterUs
	return inWindow, false, nil
}

type unattributedMatchStatus uint8

const (
	unattributedNoMatch unattributedMatchStatus = iota
	unattributedMatched
	unattributedMissingTime
)

func matchUnattributedCandidate(agg aggregatedCcldOrder, q execution.UnattributedOrderQuery, effDate timeline.Date) (unattributedMatchStatus, error) {
	if q.ExcludeBrokerOrderIDs != nil && q.ExcludeBrokerOrderIDs[agg.Odno] {
		return unattributedNoMatch, nil
	}
	if agg.Symbol != strings.TrimSpace(q.Symbol) || agg.Side != q.Side || agg.OrderQty.Ticks() != q.OrderQty.Ticks() {
		return unattributedNoMatch, nil
	}
	if q.SentAtMicros <= 0 {
		return unattributedMatched, nil
	}
	ok, missingTime, err := matchUnattributedTimestamp(agg, effDate, q.SentAtMicros)
	if err != nil {
		return unattributedNoMatch, err
	}
	if missingTime {
		return unattributedMissingTime, nil
	}
	if !ok {
		return unattributedNoMatch, nil
	}
	return unattributedMatched, nil
}

func filterUnattributedOrders(aggregated []aggregatedCcldOrder, q execution.UnattributedOrderQuery, effDate timeline.Date) ([]aggregatedCcldOrder, int, error) {
	var matches []aggregatedCcldOrder
	missingTimeMatches := 0
	for _, agg := range aggregated {
		status, err := matchUnattributedCandidate(agg, q, effDate)
		if err != nil {
			return nil, 0, err
		}
		switch status {
		case unattributedMatched:
			matches = append(matches, agg)
		case unattributedMissingTime:
			missingTimeMatches++
		}
	}
	return matches, missingTimeMatches, nil
}

func resolveUnattributedDate(q execution.UnattributedOrderQuery) timeline.Date {
	if !q.Date.IsZero() {
		return q.Date
	}
	if q.SentAtMicros > 0 {
		return timeline.DateFromKSTMicros(q.SentAtMicros)
	}
	return currentKSTDate()
}

func selectUnattributedReport(cid string, matches []aggregatedCcldOrder, missingTimeMatches int) (execution.OrderReport, error) {
	if missingTimeMatches > 0 {
		return execution.OrderReport{}, fmt.Errorf("%w: %d unattributed order(s) missing ord_tmd", execution.ErrAmbiguousOrder, missingTimeMatches)
	}
	switch len(matches) {
	case 0:
		return execution.OrderReport{}, execution.ErrOrderNotFound
	case 1:
		return orderReportFromAggregated(cid, "", matches[0]), nil
	default:
		return execution.OrderReport{}, fmt.Errorf("%w: %d matching unattributed orders", execution.ErrAmbiguousOrder, len(matches))
	}
}

func (c *Client) QueryUnattributedOrder(ctx context.Context, q execution.UnattributedOrderQuery) (execution.OrderReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cid := strings.TrimSpace(q.ClientOrderID)
	if cid == "" {
		return execution.OrderReport{}, execution.ErrEmptyClientOrderID
	}
	if strings.TrimSpace(q.Symbol) == "" || (q.Side != ledger.SideBuy && q.Side != ledger.SideSell) || q.OrderQty.Ticks() <= 0 {
		return execution.OrderReport{}, execution.ErrInvalidOrder
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	effDate := resolveUnattributedDate(q)
	rows, err := c.fetchDailyCcld(ctx, ccldQuery{date: effDate, ccldDvsn: "00"})
	if err != nil {
		return execution.OrderReport{}, err
	}
	aggregated, err := aggregateDailyCcldRows(rows)
	if err != nil {
		return execution.OrderReport{}, err
	}
	matches, missingTimeMatches, err := filterUnattributedOrders(aggregated, q, effDate)
	if err != nil {
		return execution.OrderReport{}, err
	}
	return selectUnattributedReport(cid, matches, missingTimeMatches)
}
