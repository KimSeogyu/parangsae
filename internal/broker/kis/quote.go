package kis

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
)

const statusNotTradable = "58"

func (c *Client) fetchInquirePrice(ctx context.Context, symbol, op string) (httpResult, error) {
	if err := validateKRXSymbol(symbol); err != nil {
		return httpResult{}, err
	}
	q := url.Values{}
	q.Set("FID_COND_MRKT_DIV_CODE", "J")
	q.Set("FID_INPUT_ISCD", symbol)
	u := strings.TrimRight(c.cfg.BaseURL, "/") + quotationsPathPrefix + "inquire-price?" + q.Encode()
	res, err := c.getReadOnly(ctx, u, "FHKST01010100", "")
	if err != nil {
		return httpResult{}, err
	}
	if res.statusCode != http.StatusOK {
		return httpResult{}, c.apiErrorWithToken(op, res)
	}
	return res, nil
}

func classifySymbolMarket(symbol, rawMarket string, isDelisted bool) (instrument.Market, error) {
	mktName := strings.TrimSpace(rawMarket)
	mktUpper := strings.ToUpper(mktName)
	if strings.Contains(mktUpper, "KONEX") || strings.Contains(mktName, "코넥스") ||
		strings.Contains(mktUpper, "ETN") || strings.Contains(mktUpper, "ETF") || strings.Contains(mktUpper, "ELW") {
		return 0, fmt.Errorf("kis symbol meta %s: unsupported market %q", symbol, mktName)
	}
	switch {
	case strings.HasPrefix(mktUpper, "KOSDAQ") || strings.Contains(mktName, "코스닥"):
		return instrument.MarketKRXKOSDAQ, nil
	case strings.HasPrefix(mktUpper, "KOSPI") || strings.Contains(mktName, "유가증권"):
		return instrument.MarketKRXKOSPI, nil
	case isDelisted:
		return 0, nil
	default:
		return 0, fmt.Errorf("kis symbol meta %s: unknown market %q", symbol, mktName)
	}
}

func (c *Client) FetchSymbolMeta(ctx context.Context, symbol string) (SymbolMeta, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := c.fetchInquirePrice(ctx, symbol, "symbol_meta")
	if err != nil {
		return SymbolMeta{}, err
	}
	var out struct {
		RtCd   string `json:"rt_cd"`
		Msg1   string `json:"msg1"`
		Output struct {
			RprsMrktKorName string `json:"rprs_mrkt_kor_name"`
			IscdStatClsCode string `json:"iscd_stat_cls_code"`
		} `json:"output"`
	}
	if err := json.Unmarshal(res.body, &out); err != nil {
		return SymbolMeta{}, err
	}
	if out.RtCd != "0" {
		return SymbolMeta{}, fmt.Errorf("%w: %s", ErrAPIRejected, c.scrubWithToken(out.Msg1, res.token))
	}
	statusStr := strings.TrimSpace(out.Output.IscdStatClsCode)
	isDelisted := statusStr == statusNotTradable
	market, err := classifySymbolMarket(symbol, out.Output.RprsMrktKorName, isDelisted)
	if err != nil {
		return SymbolMeta{}, err
	}
	return SymbolMeta{
		Symbol:     symbol,
		Market:     market,
		StatusCode: statusStr,
		IsDelisted: isDelisted,
	}, nil
}

func (c *Client) FetchCurrentPrice(ctx context.Context, symbol string) (fixed.Price, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res, err := c.fetchInquirePrice(ctx, symbol, "price")
	if err != nil {
		return fixed.Price{}, err
	}
	var out struct {
		RtCd   string `json:"rt_cd"`
		Msg1   string `json:"msg1"`
		Output struct {
			StckPrpr string `json:"stck_prpr"`
		} `json:"output"`
	}
	if err := json.Unmarshal(res.body, &out); err != nil {
		return fixed.Price{}, err
	}
	if out.RtCd != "0" {
		return fixed.Price{}, fmt.Errorf("%w: %s", ErrAPIRejected, c.scrubWithToken(out.Msg1, res.token))
	}
	v, err := strconv.ParseInt(strings.TrimSpace(out.Output.StckPrpr), 10, 64)
	if err != nil {
		return fixed.Price{}, err
	}
	if v <= 0 {
		return fixed.Price{}, fmt.Errorf("%w: non-positive current price %d", ErrAPIRejected, v)
	}
	return fixed.PriceFromInt(v)
}
