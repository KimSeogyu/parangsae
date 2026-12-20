package fchart

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

var reItem = regexp.MustCompile(`<item\s+data="([^"]+)"`)

type Client struct {
	baseURL string
	http    *http.Client
}

func New(baseURL string) *Client {
	if baseURL == "" {
		baseURL = "https://fchart.stock.naver.com"
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    &http.Client{Timeout: 20 * time.Second},
	}
}

func (c *Client) FetchDailyAdjusted(ctx context.Context, symbol string, market instrument.Market, count int, maxDate timeline.Date) ([]pit.MarketBar, error) {
	if count <= 0 {
		count = 4000
	}
	u := fmt.Sprintf("%s/sise.nhn?symbol=%s&timeframe=day&count=%d&requestType=0", c.baseURL, symbol, count)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fchart status=%d symbol=%s", resp.StatusCode, symbol)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return ParseFChartXML(string(body), symbol, market, maxDate)
}

func ParseFChartXML(xmlBody, symbol string, market instrument.Market, maxDate timeline.Date) ([]pit.MarketBar, error) {
	matches := reItem.FindAllStringSubmatch(xmlBody, -1)
	bars := make([]pit.MarketBar, 0, len(matches))
	var prevClose fixed.Price
	for _, m := range matches {
		parts := strings.Split(m[1], "|")
		if len(parts) != 6 {
			continue
		}
		dt, err := timeline.ParseDate(parts[0])
		if err != nil {
			continue
		}
		if !maxDate.IsZero() && dt.After(maxDate) {
			continue
		}
		o, err1 := strconv.ParseInt(parts[1], 10, 64)
		h, err2 := strconv.ParseInt(parts[2], 10, 64)
		l, err3 := strconv.ParseInt(parts[3], 10, 64)
		cl, err4 := strconv.ParseInt(parts[4], 10, 64)
		v, err5 := strconv.ParseInt(parts[5], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			continue
		}
		po, err := fixed.PriceFromInt(o)
		if err != nil {
			continue
		}
		ph, _ := fixed.PriceFromInt(h)
		pl, _ := fixed.PriceFromInt(l)
		pc, _ := fixed.PriceFromInt(cl)
		qv, _ := fixed.QtyFromInt(v)
		bar := pit.MarketBar{
			Date:        dt,
			Symbol:      symbol,
			Market:      market,
			RawOpen:     po,
			RawHigh:     ph,
			RawLow:      pl,
			RawClose:    pc,
			PrevClose:   prevClose,
			AdjClose:    pc,
			Volume:      qv,
			IsHalted:    o == 0 || v == 0,
			VerifiedRaw: false,
		}
		bars = append(bars, bar)
		prevClose = pc
	}
	return bars, nil
}
