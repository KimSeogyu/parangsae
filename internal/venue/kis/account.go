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
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type kisBalancePosition struct {
	Pdno        string `json:"pdno"`
	HldgQty     string `json:"hldg_qty"`
	PchsAvgPric string `json:"pchs_avg_pric"`
	Prpr        string `json:"prpr"`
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
	nowUs         int64
	positions     []execution.VenuePositionReport
	seenPos       map[string]fixed.Int128
	marks         map[spec.InstrumentID]execution.MarkReport
	cash          fixed.Int128
	projected     fixed.Int128
	haveCash      bool
	haveProjected bool
}

func (c *Client) fetchBalancePage(ctx context.Context, trID string, cursor contCursor) (kisBalanceResp, http.Header, error) {
	q := url.Values{}
	q.Set("CANO", c.cfg.accountNo)
	q.Set("ACNT_PRDT_CD", c.cfg.prodCode)
	q.Set("AFHR_FLPR_YN", "N")
	q.Set("OFL_YN", "")
	q.Set("INQR_DVSN", "02")
	q.Set("UNPR_DVSN", "01")
	q.Set("FUND_STTL_ICLD_YN", "N")
	q.Set("FNCG_AMT_AUTO_RDPT_YN", "N")
	q.Set("PRCS_DVSN", "00")
	q.Set("CTX_AREA_FK100", cursor.fk100)
	q.Set("CTX_AREA_NK100", cursor.nk100)
	u := strings.TrimRight(c.cfg.baseURL, "/") + "/uapi/domestic-stock/v1/trading/inquire-balance?" + q.Encode()
	res, err := c.getReadOnly(ctx, u, trID, cursor.trCont)
	if err != nil {
		return kisBalanceResp{}, nil, err
	}
	if res.statusCode != http.StatusOK {
		return kisBalanceResp{}, nil, c.apiErrorWithToken("balance", res)
	}
	var out kisBalanceResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return kisBalanceResp{}, nil, err
	}
	if out.RtCd != "0" {
		return kisBalanceResp{}, nil, c.apiErrorWithToken("balance", res)
	}
	return out, res.header, nil
}

func applyBalanceSummary(acc *balanceAccumulator, summaries []kisBalanceSummary) error {
	if len(summaries) == 0 {
		return nil
	}
	parsedCash, err := parseKISSignedInt(summaries[0].DncaTotAmt)
	if err != nil {
		return fmt.Errorf("kis balance dnca_tot_amt %q: %w", summaries[0].DncaTotAmt, err)
	}
	if !acc.haveCash {
		acc.cash = parsedCash
		acc.haveCash = true
	}
	prvsRaw := strings.TrimSpace(summaries[0].PrvsRcdlExccAmt)
	if prvsRaw == "" {
		return nil
	}
	parsedProj, err := parseKISSignedInt(prvsRaw)
	if err != nil {
		return fmt.Errorf("kis balance prvs_rcdl_excc_amt %q: %w", prvsRaw, err)
	}
	if !acc.haveProjected {
		acc.projected = parsedProj
		acc.haveProjected = true
	}
	return nil
}

func parseOptionalKISDecimal(raw string) (fixed.Int128, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fixed.Int128{}, nil
	}
	return fixed.ParseInt128(s)
}

func (c *Client) applyBalancePositions(acc *balanceAccumulator, rows []kisBalancePosition) error {
	for _, p := range rows {
		sym := strings.TrimSpace(p.Pdno)
		if sym == "" && strings.TrimSpace(p.HldgQty) == "" {
			continue
		}
		if sym == "" {
			return fmt.Errorf("%w: empty pdno with hldg_qty %q", ErrPayloadInvalid, p.HldgQty)
		}
		qty, err := parseKISQty(p.HldgQty)
		if err != nil {
			return fmt.Errorf("kis balance %s hldg_qty %q: %w", sym, p.HldgQty, err)
		}
		if prevQty, dup := acc.seenPos[sym]; dup {
			if prevQty != qty {
				return fmt.Errorf("%w: conflicting duplicate balance row for %s (%s vs %s)", ErrPayloadInvalid, sym, prevQty, qty)
			}
			continue
		}
		acc.seenPos[sym] = qty
		if err := c.recordPositionRow(acc, sym, qty, p); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) recordPositionRow(acc *balanceAccumulator, sym string, qty fixed.Int128, p kisBalancePosition) error {
	entryPx, err := parseOptionalKISDecimal(p.PchsAvgPric)
	if err != nil {
		return fmt.Errorf("kis balance %s pchs_avg_pric %q: %w", sym, p.PchsAvgPric, err)
	}
	markPx, err := parseOptionalKISDecimal(p.Prpr)
	if err != nil {
		return fmt.Errorf("kis balance %s prpr %q: %w", sym, p.Prpr, err)
	}
	id := c.instrumentIDForSymbol(sym)
	if markPx.Sign() > 0 {
		acc.marks[id] = execution.MarkReport{Price: markPx, TsUtcUs: acc.nowUs}
	}
	if qty.Sign() > 0 {
		acc.positions = append(acc.positions, execution.VenuePositionReport{
			InstrumentID: id,
			SignedQty:    qty,
			EntryPrice:   entryPx,
			MarkPrice:    markPx,
			MarginMode:   spec.MarginCashOnly,
		})
	}
	return nil
}

func (c *Client) fetchAllBalancePages(ctx context.Context, trID string, nowUs int64) (balanceAccumulator, error) {
	acc := balanceAccumulator{
		nowUs:   nowUs,
		seenPos: make(map[string]fixed.Int128),
		marks:   make(map[spec.InstrumentID]execution.MarkReport),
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
		if err := c.applyBalancePositions(&acc, out.Output1); err != nil {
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

func (c *Client) QueryAccountState(ctx context.Context, ids []spec.InstrumentID) (execution.AccountBalanceReport, []execution.VenuePositionReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	trID := "VTTC8434R"
	if c.cfg.env == spec.EnvLive {
		trID = "TTTC8434R"
	}
	nowUs := time.Now().UTC().UnixMicro()
	acc, err := c.fetchAllBalancePages(ctx, trID, nowUs)
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	if !acc.haveCash {
		return execution.AccountBalanceReport{}, nil, fmt.Errorf("%w: balance response missing output2 cash summary", ErrAPIRejected)
	}
	for _, id := range ids {
		if id.VenueID != spec.VenueIDKRX || acc.marks[id].Price.Sign() > 0 {
			continue
		}
		if px, err := c.FetchCurrentPrice(ctx, id.NativeSymbol); err == nil && px.Sign() > 0 {
			acc.marks[id] = execution.MarkReport{Price: px, TsUtcUs: time.Now().UTC().UnixMicro()}
		}
	}
	var projected map[spec.AssetID]fixed.Int128
	if acc.haveProjected {
		projected = map[spec.AssetID]fixed.Int128{spec.AssetKRW: acc.projected}
	}
	return execution.AccountBalanceReport{
		Cash:           map[spec.AssetID]fixed.Int128{spec.AssetKRW: acc.cash},
		ProjectedTotal: projected,
		Marks:          acc.marks,
	}, acc.positions, nil
}
