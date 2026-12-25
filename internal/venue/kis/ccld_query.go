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
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type ccldQuery struct {
	fromDate timeline.Date
	toDate   timeline.Date
	ccldDvsn string
	orgNo    string
	odno     string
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
	q := url.Values{}
	q.Set("CANO", c.cfg.accountNo)
	q.Set("ACNT_PRDT_CD", c.cfg.prodCode)
	q.Set("INQR_STRT_DT", cq.fromDate.Compact())
	q.Set("INQR_END_DT", cq.toDate.Compact())
	q.Set("SLL_BUY_DVSN_CD", "00")
	q.Set("INQR_DVSN", "00")
	q.Set("PDNO", "")
	q.Set("CCLD_DVSN", cq.ccldDvsn)
	q.Set("ORD_GNO_BRNO", strings.TrimSpace(cq.orgNo))
	q.Set("ODNO", strings.TrimSpace(cq.odno))
	q.Set("INQR_DVSN_3", "00")
	q.Set("INQR_DVSN_1", "")
	q.Set("CTX_AREA_FK100", cursor.fk100)
	q.Set("CTX_AREA_NK100", cursor.nk100)
	u := strings.TrimRight(c.cfg.baseURL, "/") + "/uapi/domestic-stock/v1/trading/inquire-daily-ccld?" + q.Encode()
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
		return kisDailyCcldResp{}, nil, fmt.Errorf("%w: daily_ccld response is not valid JSON: %w", ErrPayloadInvalid, err)
	}
	if out.RtCd != "0" {
		return kisDailyCcldResp{}, nil, c.apiErrorWithToken("daily_ccld", res)
	}
	return out, res.header, nil
}

func appendNewCcldPage(dst, pageRows []kisDailyCcldRow, seenPrevPages map[kisDailyCcldRow]int) []kisDailyCcldRow {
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
	if cq.fromDate.IsZero() {
		cq.fromDate = currentKSTDate()
	}
	if cq.toDate.IsZero() || cq.toDate.Before(cq.fromDate) {
		cq.toDate = cq.fromDate
	}
	trID := "VTTC8001R"
	if c.cfg.env == spec.EnvLive {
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

func (c *Client) fetchOrderStatusRows(ctx context.Context, cq ccldQuery) ([]kisDailyCcldRow, error) {
	rows, err := c.fetchDailyCcld(ctx, cq)
	if err != nil && isTransientFailure(err) {
		return nil, fmt.Errorf("kis order status unavailable: %w", err)
	}
	return rows, err
}

func (c *Client) orderStatusReportFromAgg(clientOrderID, fallbackOrgNo string, agg aggregatedCcldOrder) execution.OrderStatusReport {
	outOrg := agg.OrgNo
	if outOrg == "" {
		outOrg = fallbackOrgNo
	}
	var ordUs int64
	if dt, err := timeline.ParseDate(agg.OrdDt); err == nil && agg.OrdTmd != "" {
		if us, err := parseKSTOrderTimeMicros(dt, agg.OrdTmd); err == nil {
			ordUs = int64(us)
		}
	}
	ordType := spec.OrderMarket
	if agg.LimitPrice.Sign() > 0 {
		ordType = spec.OrderLimit
	}
	return execution.OrderStatusReport{
		ClientOrderID: clientOrderID,
		VenueOrderID:  formatVenueOrderID(outOrg, agg.Odno),
		InstrumentID:  c.instrumentIDForSymbol(agg.Symbol),
		Side:          agg.Side,
		OrderType:     ordType,
		State:         agg.State,
		Qty:           agg.OrderQty,
		LimitPrice:    agg.LimitPrice,
		FilledQty:     agg.FilledQty,
		AvgFillPrice:  agg.AvgFillPrice,
		FeeAsset:      spec.AssetKRW,
		Fills:         agg.Fills,
		CreatedAtUs:   ordUs,
		UpdatedAtUs:   ordUs,
	}
}

func (c *Client) QueryOrder(ctx context.Context, req execution.QueryOrderReq) (execution.OrderStatusReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(req.ClientOrderID) == "" {
		return execution.OrderStatusReport{}, fmt.Errorf("%w: empty client_order_id", ErrAPIRejected)
	}
	targetOrgNo, targetOrdID := splitVenueOrderID(req.VenueOrderID)
	if targetOrdID == "" {
		return execution.OrderStatusReport{}, execution.ErrOrderNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	today := currentKSTDate()
	fromDate := today
	if req.SubmittedAtUs > 0 {
		fromDate = timeline.DateFromKSTMicros(timeline.UtcMicros(req.SubmittedAtUs))
	}
	toDate := today
	if fromDate.After(toDate) {
		toDate = fromDate
	}
	rows, err := c.fetchOrderStatusRows(ctx, ccldQuery{fromDate: fromDate, toDate: toDate, ccldDvsn: "00", orgNo: targetOrgNo, odno: targetOrdID})
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	aggregated, err := aggregateDailyCcldRows(rows)
	if err != nil {
		return execution.OrderStatusReport{}, err
	}
	for _, agg := range aggregated {
		if agg.Odno != targetOrdID {
			continue
		}
		if targetOrgNo != "" && agg.OrgNo != "" && agg.OrgNo != targetOrgNo {
			continue
		}
		return c.orderStatusReportFromAgg(req.ClientOrderID, targetOrgNo, agg), nil
	}
	return execution.OrderStatusReport{}, execution.ErrOrderNotFound
}

func (c *Client) QueryOpenOrders(ctx context.Context, ids []spec.InstrumentID) ([]execution.OrderStatusReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	today := currentKSTDate()
	rows, err := c.fetchDailyCcld(ctx, ccldQuery{fromDate: today, toDate: today, ccldDvsn: "02"})
	if err != nil {
		return nil, err
	}
	aggregated, err := aggregateDailyCcldRows(rows)
	if err != nil {
		return nil, err
	}
	symFilter := makeSymbolFilter(ids)
	var out []execution.OrderStatusReport
	for _, agg := range aggregated {
		if agg.IsCanceled || agg.RemainingQty.Sign() <= 0 || agg.FilledQty.Cmp(agg.OrderQty) >= 0 {
			continue
		}
		if len(symFilter) > 0 && !symFilter[agg.Symbol] {
			continue
		}
		out = append(out, c.orderStatusReportFromAgg("", "", agg))
	}
	return out, nil
}

func makeSymbolFilter(ids []spec.InstrumentID) map[string]bool {
	if len(ids) == 0 {
		return nil
	}
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id.VenueID == spec.VenueIDKRX && id.NativeSymbol != "" {
			m[id.NativeSymbol] = true
		}
	}
	return m
}

func (c *Client) QueryUnattributedOrders(ctx context.Context, fromUs, toUs int64) ([]execution.OrderStatusReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	fromDate, toDate := ccldWindowDates(fromUs, toUs)
	rows, err := c.fetchDailyCcld(ctx, ccldQuery{fromDate: fromDate, toDate: toDate, ccldDvsn: "00"})
	if err != nil {
		return nil, err
	}
	aggregated, err := aggregateDailyCcldRows(rows)
	if err != nil {
		return nil, err
	}
	var out []execution.OrderStatusReport
	for _, agg := range aggregated {
		rep := c.orderStatusReportFromAgg("", "", agg)
		if (fromUs > 0 || toUs > 0) && rep.CreatedAtUs > 0 {
			if (fromUs > 0 && rep.CreatedAtUs < fromUs) || (toUs > 0 && rep.CreatedAtUs > toUs) {
				continue
			}
		}
		out = append(out, rep)
	}
	return out, nil
}

func ccldWindowDates(fromUs, toUs int64) (timeline.Date, timeline.Date) {
	today := currentKSTDate()
	fromDate := today
	toDate := today
	if fromUs > 0 {
		fromDate = timeline.DateFromKSTMicros(timeline.UtcMicros(fromUs))
	}
	if toUs > 0 {
		toDate = timeline.DateFromKSTMicros(timeline.UtcMicros(toUs))
	}
	if toDate.Before(fromDate) {
		toDate = fromDate
	}
	return fromDate, toDate
}
