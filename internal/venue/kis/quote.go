package kis

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type SessionQuote struct {
	Symbol     string
	Price      fixed.Int128
	UpperLimit fixed.Int128
	LowerLimit fixed.Int128
	Volume     fixed.Int128
	StatusCode string
}

func (q SessionQuote) IsHalted() (bool, error) {
	if q.StatusCode == "" {
		return false, fmt.Errorf("%w: session quote %s has no iscd_stat_cls_code, so a trading halt cannot be ruled out", ErrAPIRejected, q.Symbol)
	}
	return q.StatusCode == statusNotTradable, nil
}

func (c *Client) FetchCurrentPrice(ctx context.Context, symbol string) (fixed.Int128, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := c.fetchInquirePrice(ctx, symbol, "price")
	if err != nil {
		return fixed.Int128{}, err
	}
	var out struct {
		RtCd   string `json:"rt_cd"`
		Msg1   string `json:"msg1"`
		Output struct {
			StckPrpr string `json:"stck_prpr"`
		} `json:"output"`
	}
	if err := json.Unmarshal(res.body, &out); err != nil {
		return fixed.Int128{}, err
	}
	if out.RtCd != "0" {
		return fixed.Int128{}, fmt.Errorf("%w: %s", ErrAPIRejected, c.scrubWithToken(out.Msg1, res.token))
	}
	px, err := parseKISPrice(out.Output.StckPrpr)
	if err != nil {
		return fixed.Int128{}, err
	}
	if px.Sign() <= 0 {
		return fixed.Int128{}, fmt.Errorf("%w: non-positive current price %s", ErrAPIRejected, px)
	}
	return px, nil
}

func (c *Client) FetchSessionQuote(ctx context.Context, symbol string) (SessionQuote, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := c.fetchInquirePrice(ctx, symbol, "session_quote")
	if err != nil {
		return SessionQuote{}, err
	}
	var out sessionQuoteResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return SessionQuote{}, err
	}
	if out.RtCd != "0" {
		return SessionQuote{}, fmt.Errorf("%w: %s", ErrAPIRejected, c.scrubWithToken(out.Msg1, res.token))
	}
	return out.quote(symbol)
}

type sessionQuoteResp struct {
	RtCd   string `json:"rt_cd"`
	Msg1   string `json:"msg1"`
	Output struct {
		StckPrpr        string `json:"stck_prpr"`
		StckMxpr        string `json:"stck_mxpr"`
		StckLlam        string `json:"stck_llam"`
		AcmlVol         string `json:"acml_vol"`
		IscdStatClsCode string `json:"iscd_stat_cls_code"`
	} `json:"output"`
}

func (r sessionQuoteResp) quote(symbol string) (SessionQuote, error) {
	price, err := parseKISPrice(r.Output.StckPrpr)
	if err != nil {
		return SessionQuote{}, fmt.Errorf("kis session quote %s stck_prpr %q: %w", symbol, r.Output.StckPrpr, err)
	}
	upper, err := parseKISPrice(r.Output.StckMxpr)
	if err != nil {
		return SessionQuote{}, fmt.Errorf("kis session quote %s stck_mxpr %q: %w", symbol, r.Output.StckMxpr, err)
	}
	lower, err := parseKISPrice(r.Output.StckLlam)
	if err != nil {
		return SessionQuote{}, fmt.Errorf("kis session quote %s stck_llam %q: %w", symbol, r.Output.StckLlam, err)
	}
	volume, err := parseKISQty(r.Output.AcmlVol)
	if err != nil {
		return SessionQuote{}, fmt.Errorf("kis session quote %s acml_vol %q: %w", symbol, r.Output.AcmlVol, err)
	}
	if lower.Sign() <= 0 || price.Cmp(lower) < 0 || price.Cmp(upper) > 0 {
		return SessionQuote{}, fmt.Errorf("%w: session quote %s price %s is outside its limits %s..%s", ErrAPIRejected, symbol, r.Output.StckPrpr, r.Output.StckLlam, r.Output.StckMxpr)
	}
	return SessionQuote{
		Symbol:     symbol,
		Price:      price,
		UpperLimit: upper,
		LowerLimit: lower,
		Volume:     volume,
		StatusCode: strings.TrimSpace(r.Output.IscdStatClsCode),
	}, nil
}
