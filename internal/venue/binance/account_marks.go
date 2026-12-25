package binance

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type wireBookTicker struct {
	Symbol   string `json:"symbol"`
	BidPrice string `json:"bidPrice"`
	AskPrice string `json:"askPrice"`
}

type wirePremiumIndex struct {
	Symbol     string `json:"symbol"`
	MarkPrice  string `json:"markPrice"`
	IndexPrice string `json:"indexPrice"`
	Time       int64  `json:"time"`
}

func (c *Client) fetchSpotMarks(ctx context.Context, ids []spec.InstrumentID) (map[spec.InstrumentID]execution.MarkReport, error) {
	tickers, err := c.fetchBookTickers(ctx, "/api/v3/ticker/bookTicker", ids)
	if err != nil {
		return nil, err
	}
	nowUs := c.http.nowFn().UnixMicro()
	marks := make(map[spec.InstrumentID]execution.MarkReport, len(ids))
	for _, id := range ids {
		bt, ok := tickers[id.NativeSymbol]
		if !ok {
			continue
		}
		mr, err := bookTickerToMark(bt, nowUs)
		if err != nil {
			return nil, err
		}
		marks[id] = mr
	}
	return marks, nil
}

func (c *Client) fetchPerpMarks(ctx context.Context, ids []spec.InstrumentID) (map[spec.InstrumentID]execution.MarkReport, error) {
	if len(ids) == 0 {
		return make(map[spec.InstrumentID]execution.MarkReport), nil
	}
	prem, err := c.fetchPerpPremiumMap(ctx, ids)
	if err != nil {
		return nil, err
	}
	tickers, err := c.fetchBookTickers(ctx, "/fapi/v1/ticker/bookTicker", ids)
	if err != nil {
		return nil, err
	}
	nowUs := c.http.nowFn().UnixMicro()
	marks := make(map[spec.InstrumentID]execution.MarkReport, len(ids))
	for _, id := range ids {
		mr, err := buildPerpMarkReport(prem[id.NativeSymbol], tickers[id.NativeSymbol], nowUs)
		if err != nil {
			return nil, err
		}
		marks[id] = mr
	}
	return marks, nil
}

func (c *Client) fetchPerpPremiumMap(ctx context.Context, ids []spec.InstrumentID) (map[string]wirePremiumIndex, error) {
	q := url.Values{}
	if len(ids) == 1 {
		q.Set("symbol", ids[0].NativeSymbol)
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: "/fapi/v1/premiumIndex", query: q})
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, mapHTTPError("perp_premium_index", res, nil, c.cfg.Creds)
	}
	return decodePremiumIndexList(res.body)
}

func decodePremiumIndexList(body []byte) (map[string]wirePremiumIndex, error) {
	trimmed := strings.TrimSpace(string(body))
	out := make(map[string]wirePremiumIndex)
	if strings.HasPrefix(trimmed, "[") {
		var list []wirePremiumIndex
		if err := json.Unmarshal(body, &list); err != nil {
			return nil, err
		}
		for _, item := range list {
			out[item.Symbol] = item
		}
		return out, nil
	}
	var one wirePremiumIndex
	if err := json.Unmarshal(body, &one); err != nil {
		return nil, err
	}
	if one.Symbol != "" {
		out[one.Symbol] = one
	}
	return out, nil
}

func (c *Client) fetchBookTickers(ctx context.Context, path string, ids []spec.InstrumentID) (map[string]wireBookTicker, error) {
	q := url.Values{}
	if len(ids) == 1 {
		q.Set("symbol", ids[0].NativeSymbol)
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: path, query: q})
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, mapHTTPError("book_ticker", res, nil, c.cfg.Creds)
	}
	trimmed := strings.TrimSpace(string(res.body))
	out := make(map[string]wireBookTicker)
	if strings.HasPrefix(trimmed, "[") {
		var list []wireBookTicker
		if err := json.Unmarshal(res.body, &list); err != nil {
			return nil, err
		}
		for _, item := range list {
			out[item.Symbol] = item
		}
		return out, nil
	}
	var one wireBookTicker
	if err := json.Unmarshal(res.body, &one); err != nil {
		return nil, err
	}
	if one.Symbol != "" {
		out[one.Symbol] = one
	}
	return out, nil
}

func bookTickerToMark(bt wireBookTicker, nowUs int64) (execution.MarkReport, error) {
	bid, err := parseBinanceDecimal(bt.BidPrice)
	if err != nil {
		return execution.MarkReport{}, err
	}
	ask, err := parseBinanceDecimal(bt.AskPrice)
	if err != nil {
		return execution.MarkReport{}, err
	}
	var mid fixed.Int128
	if bid.Sign() > 0 && ask.Sign() > 0 {
		sum, err := bid.Add(ask)
		if err != nil {
			return execution.MarkReport{}, err
		}
		mid, _ = sum.MulDivFloor(fixed.Int128FromRaw(1), fixed.Int128FromRaw(2))
	} else if bid.Sign() > 0 {
		mid = bid
	} else {
		mid = ask
	}
	return execution.MarkReport{
		Price: mid, BidPrice: bid, AskPrice: ask,
		HasBid: bid.Sign() > 0, HasAsk: ask.Sign() > 0, TsUtcUs: nowUs,
	}, nil
}

func buildPerpMarkReport(pm wirePremiumIndex, bt wireBookTicker, nowUs int64) (execution.MarkReport, error) {
	mr, err := bookTickerToMark(bt, nowUs)
	if err != nil {
		return execution.MarkReport{}, err
	}
	if pm.MarkPrice != "" {
		mp, err := parseBinanceDecimal(pm.MarkPrice)
		if err != nil {
			return execution.MarkReport{}, err
		}
		mr.Price = mp
	}
	if pm.IndexPrice != "" {
		ip, err := parseBinanceDecimal(pm.IndexPrice)
		if err != nil {
			return execution.MarkReport{}, err
		}
		mr.IndexPrice = ip
	}
	if pm.Time > 0 {
		mr.TsUtcUs = pm.Time * 1000
	}
	return mr, nil
}
