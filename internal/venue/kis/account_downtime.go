package kis

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type kisPeriodProfitRow struct {
	TradDt   string `json:"trad_dt"`
	Pdno     string `json:"pdno"`
	DvsnName string `json:"dvsn_name"`
	TradDvsn string `json:"trad_dvsn_name"`
	ExccAmt  string `json:"excc_amt"`
	TrAmt    string `json:"tr_amt"`
}

type kisPeriodProfitResp struct {
	RtCd         string               `json:"rt_cd"`
	MsgCd        string               `json:"msg_cd"`
	Msg1         string               `json:"msg1"`
	CtxAreaFK100 string               `json:"ctx_area_fk100"`
	CtxAreaNK100 string               `json:"ctx_area_nk100"`
	Output1      []kisPeriodProfitRow `json:"output1"`
}

func (c *Client) fetchPeriodProfitPage(ctx context.Context, fromDate, toDate timeline.Date, cursor contCursor) (kisPeriodProfitResp, http.Header, error) {
	q := url.Values{}
	q.Set("CANO", c.cfg.accountNo)
	q.Set("ACNT_PRDT_CD", c.cfg.prodCode)
	q.Set("INQR_STRT_DT", fromDate.Compact())
	q.Set("INQR_END_DT", toDate.Compact())
	q.Set("SORT_DVSN", "00")
	q.Set("INQR_DVSN", "00")
	q.Set("CBLC_DVSN", "00")
	q.Set("PDNO", "")
	q.Set("CTX_AREA_FK100", cursor.fk100)
	q.Set("CTX_AREA_NK100", cursor.nk100)
	u := strings.TrimRight(c.cfg.baseURL, "/") + "/uapi/domestic-stock/v1/trading/inquire-period-trade-profit?" + q.Encode()
	res, err := c.getReadOnly(ctx, u, "CTRP6548R", cursor.trCont)
	if err != nil {
		return kisPeriodProfitResp{}, nil, err
	}
	if res.statusCode != http.StatusOK {
		return kisPeriodProfitResp{}, nil, c.apiErrorWithToken("period_profit", res)
	}
	var out kisPeriodProfitResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return kisPeriodProfitResp{}, nil, err
	}
	if out.RtCd != "0" {
		return kisPeriodProfitResp{}, nil, c.apiErrorWithToken("period_profit", res)
	}
	return out, res.header, nil
}

func (c *Client) QueryDowntimeLedgerEvents(ctx context.Context, fromUs, toUs int64) ([]execution.DowntimeLedgerEvent, error) {
	if c.cfg.env != spec.EnvLive {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	fromDate, toDate := ccldWindowDates(fromUs, toUs)
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		return nil, err
	}
	var events []execution.DowntimeLedgerEvent
	cursor := contCursor{op: "period_profit"}
	for page := 0; page < maxContPages; page++ {
		out, hdr, err := c.fetchPeriodProfitPage(ctx, fromDate, toDate, cursor)
		if err != nil {
			return nil, err
		}
		events, err = appendPeriodProfitRows(cal, events, out.Output1, toUs)
		if err != nil {
			return nil, err
		}
		done, err := cursor.advance(hdr, out.CtxAreaFK100, out.CtxAreaNK100, page)
		if err != nil {
			return nil, err
		}
		if done {
			return events, nil
		}
	}
	return nil, fmt.Errorf("kis period_profit: exceeded max pagination pages (%d)", maxContPages)
}

func appendPeriodProfitRows(cal spec.Calendar, dst []execution.DowntimeLedgerEvent, rows []kisPeriodProfitRow, toUs int64) ([]execution.DowntimeLedgerEvent, error) {
	for _, row := range rows {
		ev, ok, err := convertPeriodProfitRow(cal, row, toUs, len(dst))
		if err != nil {
			return nil, err
		}
		if ok {
			dst = append(dst, ev)
		}
	}
	return dst, nil
}

func convertPeriodProfitRow(cal spec.Calendar, row kisPeriodProfitRow, fallbackUs int64, seq int) (execution.DowntimeLedgerEvent, bool, error) {
	label := strings.TrimSpace(row.DvsnName)
	if label == "" {
		label = strings.TrimSpace(row.TradDvsn)
	}
	kind := classifyDowntimeLabel(label)
	if kind == "" {
		return execution.DowntimeLedgerEvent{}, false, nil
	}
	rawAmt := strings.TrimSpace(row.ExccAmt)
	if rawAmt == "" {
		rawAmt = strings.TrimSpace(row.TrAmt)
	}
	amt, err := parseKISSignedInt(rawAmt)
	if err != nil || amt.IsZero() {
		return execution.DowntimeLedgerEvent{}, false, err
	}
	availUs := fallbackUs
	dateStr := strings.TrimSpace(row.TradDt)
	if dt, err := timeline.ParseDate(dateStr); err == nil {
		dateStr = dt.Compact()
		availUs = cal.SessionCloseMicros(dt)
	}
	payload, err := encodeLedgerEventPayload(kind, amt)
	if err != nil {
		return execution.DowntimeLedgerEvent{}, false, err
	}
	var instID spec.InstrumentID
	if kind == "corp_action" && strings.TrimSpace(row.Pdno) != "" {
		instID = spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: strings.TrimSpace(row.Pdno)}
	}
	return execution.DowntimeLedgerEvent{
		VenueEventID: fmt.Sprintf("kis:CTRP6548R:%s:%d", dateStr, seq),
		EventKind:    kind,
		InstrumentID: instID,
		Asset:        spec.AssetKRW,
		Amount:       amt,
		AvailUs:      availUs,
		PayloadJSON:  payload,
	}, true, nil
}

func classifyDowntimeLabel(label string) string {
	switch {
	case strings.Contains(label, "배당"):
		return "corp_action"
	case strings.Contains(label, "이자"):
		return "interest_settled"
	case strings.Contains(label, "결제"):
		return "settlement_matured"
	case strings.Contains(label, "입금"), strings.Contains(label, "출금"), strings.Contains(label, "이체"):
		return "external_cashflow"
	default:
		return ""
	}
}

func encodeLedgerEventPayload(kind string, amt fixed.Int128) ([]byte, error) {
	if kind == "corp_action" {
		return json.Marshal(timeline.CorpActionPayload{Kind: timeline.CorpActionCashDividend, CashPerShare: amt})
	}
	if kind == "external_cashflow" {
		return json.Marshal(struct {
			Asset spec.AssetID `json:"asset"`
			Delta fixed.Int128 `json:"delta"`
		}{Asset: spec.AssetKRW, Delta: amt})
	}
	return json.Marshal(struct {
		Asset  spec.AssetID `json:"asset"`
		Amount fixed.Int128 `json:"amount"`
	}{Asset: spec.AssetKRW, Amount: amt})
}
