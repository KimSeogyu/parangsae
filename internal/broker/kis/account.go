package kis

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
)

type kisBalancePosition struct {
	Pdno    string `json:"pdno"`
	HldgQty string `json:"hldg_qty"`
}

type kisBalanceSummary struct {
	DncaTotAmt      string `json:"dnca_tot_amt"`
	PrvsRcdlExccAmt string `json:"prvs_rcdl_excc_amt"`
}

type kisBalanceResp struct {
	RtCd         string               `json:"rt_cd"`
	MsgCd        string               `json:"msg_cd"`
	Msg1         string               `json:"msg1"`
	CtxAreaFK100 string               `json:"ctx_area_fk100"`
	CtxAreaNK100 string               `json:"ctx_area_nk100"`
	Output1      []kisBalancePosition `json:"output1"`
	Output2      []kisBalanceSummary  `json:"output2"`
}

type balanceAccumulator struct {
	positions     map[string]fixed.Qty
	seenPos       map[string]fixed.Qty
	cash          fixed.Cash
	settledCash   fixed.Cash
	haveCash      bool
	haveSettledT2 bool
}

func (c *Client) fetchBalancePage(ctx context.Context, trID string, cursor contCursor) (kisBalanceResp, http.Header, error) {
	q := url.Values{}
	q.Set("CANO", c.cfg.AccountNo)
	q.Set("ACNT_PRDT_CD", c.cfg.ProdCode)
	q.Set("AFHR_FLPR_YN", "N")
	q.Set("OFL_YN", "")
	q.Set("INQR_DVSN", "02")
	q.Set("UNPR_DVSN", "01")
	q.Set("FUND_STTL_ICLD_YN", "N")
	q.Set("FNCG_AMT_AUTO_RDPT_YN", "N")
	q.Set("PRCS_DVSN", "00")
	q.Set("CTX_AREA_FK100", cursor.fk100)
	q.Set("CTX_AREA_NK100", cursor.nk100)
	u := strings.TrimRight(c.cfg.BaseURL, "/") + "/uapi/domestic-stock/v1/trading/inquire-balance?" + q.Encode()
	res, err := c.getReadOnly(ctx, u, trID, cursor.trCont)
	if err != nil {
		return kisBalanceResp{}, nil, err
	}
	if res.statusCode != http.StatusOK {
		return kisBalanceResp{}, nil, c.apiError("balance", res.statusCode, res.body)
	}
	var out kisBalanceResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return kisBalanceResp{}, nil, err
	}
	if out.RtCd != "0" {
		return kisBalanceResp{}, nil, fmt.Errorf("%w: %s", ErrAPIRejected, c.scrub(formatKISRejectReason(out.MsgCd, out.Msg1)))
	}
	return out, res.header, nil
}

func parseBalanceCash(field, raw string) (fixed.Cash, error) {
	val, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return fixed.Cash{}, fmt.Errorf("kis balance %s %q: %w", field, raw, err)
	}
	cash, err := fixed.CashFromInt(val)
	if err != nil {
		return fixed.Cash{}, fmt.Errorf("kis balance %s %q: %w", field, raw, err)
	}
	return cash, nil
}

func applyBalanceSummary(acc *balanceAccumulator, summaries []kisBalanceSummary) error {
	if len(summaries) == 0 {
		return nil
	}
	parsedCash, err := parseBalanceCash("dnca_tot_amt", summaries[0].DncaTotAmt)
	if err != nil {
		return err
	}
	if !acc.haveCash {
		acc.cash = parsedCash
		acc.haveCash = true
	}
	prvsRaw := strings.TrimSpace(summaries[0].PrvsRcdlExccAmt)
	if prvsRaw == "" {
		return nil
	}
	parsedSettled, err := parseBalanceCash("prvs_rcdl_excc_amt", prvsRaw)
	if err != nil {
		return err
	}
	if !acc.haveSettledT2 {
		acc.settledCash = parsedSettled
		acc.haveSettledT2 = true
	}
	return nil
}

func applyBalancePositions(acc *balanceAccumulator, rows []kisBalancePosition) error {
	for _, p := range rows {
		sym := strings.TrimSpace(p.Pdno)
		if sym == "" && strings.TrimSpace(p.HldgQty) == "" {
			continue
		}
		if sym == "" {
			return fmt.Errorf("kis balance: empty pdno with hldg_qty %q", p.HldgQty)
		}
		qQty, err := parseKISQty(p.HldgQty)
		if err != nil {
			return fmt.Errorf("kis balance %s hldg_qty %q: %w", sym, p.HldgQty, err)
		}
		if prevQty, dup := acc.seenPos[sym]; dup {
			if prevQty != qQty {
				return fmt.Errorf("%w: conflicting duplicate balance row for %s (%d vs %d)", execution.ErrPayloadInvalid, sym, prevQty.Ticks(), qQty.Ticks())
			}
			continue
		}
		acc.seenPos[sym] = qQty
		if qQty.Ticks() > 0 {
			acc.positions[sym] = qQty
		}
	}
	return nil
}

func (c *Client) fetchOpenOrders(ctx context.Context) ([]execution.OpenBrokerOrder, error) {
	openRows, err := c.fetchDailyCcld(ctx, ccldQuery{date: currentKSTDate(), ccldDvsn: "02"})
	if err != nil {
		return nil, err
	}
	aggregatedOpen, err := aggregateDailyCcldRows(openRows)
	if err != nil {
		return nil, err
	}
	var openOrders []execution.OpenBrokerOrder
	for _, agg := range aggregatedOpen {
		if agg.IsCanceled || agg.RemainingQty.Ticks() <= 0 || agg.FilledQty.Ticks() >= agg.OrderQty.Ticks() {
			continue
		}
		openOrders = append(openOrders, execution.OpenBrokerOrder{
			BrokerOrgNo:   agg.OrgNo,
			BrokerOrderID: agg.Odno,
			Symbol:        agg.Symbol,
			Side:          agg.Side,
			OrderQty:      agg.OrderQty,
			FilledQty:     agg.FilledQty,
			RemainingQty:  agg.RemainingQty,
		})
	}
	return openOrders, nil
}

func (c *Client) fetchAllBalancePages(ctx context.Context, trID string) (balanceAccumulator, error) {
	acc := balanceAccumulator{
		positions: make(map[string]fixed.Qty),
		seenPos:   make(map[string]fixed.Qty),
	}
	cursor := contCursor{op: "balance"}
	for page := 0; page < maxContPages; page++ {
		out, hdr, err := c.fetchBalancePage(ctx, trID, cursor)
		if err != nil {
			return balanceAccumulator{}, err
		}
		if err := applyBalanceSummary(&acc, out.Output2); err != nil {
			return balanceAccumulator{}, err
		}
		if err := applyBalancePositions(&acc, out.Output1); err != nil {
			return balanceAccumulator{}, err
		}
		done, err := cursor.advance(hdr, out.CtxAreaFK100, out.CtxAreaNK100, page)
		if err != nil {
			return balanceAccumulator{}, err
		}
		if done {
			return acc, nil
		}
	}
	return balanceAccumulator{}, fmt.Errorf("kis balance: exceeded max pagination pages (%d)", maxContPages)
}

func (c *Client) FetchAccountState(ctx context.Context) (execution.AccountState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	trID := "VTTC8434R"
	if c.cfg.Mode == execution.ModeLive {
		trID = "TTTC8434R"
	}
	acc, err := c.fetchAllBalancePages(ctx, trID)
	if err != nil {
		return execution.AccountState{}, err
	}
	if !acc.haveCash {
		return execution.AccountState{}, fmt.Errorf("%w: balance response missing output2 cash summary", ErrAPIRejected)
	}
	openOrders, err := c.fetchOpenOrders(ctx)
	if err != nil {
		return execution.AccountState{}, err
	}
	return execution.AccountState{
		Cash:             acc.cash,
		SettledT2Cash:    acc.settledCash,
		HasSettledT2Cash: acc.haveSettledT2,
		Positions:        acc.positions,
		OpenOrders:       openOrders,
	}, nil
}
