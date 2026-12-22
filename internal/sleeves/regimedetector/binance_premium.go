package regimedetector

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type binancePremiumRaw struct {
	Symbol          string `json:"symbol"`
	MarkPrice       string `json:"markPrice"`
	IndexPrice      string `json:"indexPrice"`
	LastFundingRate string `json:"lastFundingRate"`
	Time            int64  `json:"time"`
}

func FetchBinancePremiumIndex(client *http.Client, symbol string) (LiveBasisPoint, error) {
	endpoint := fmt.Sprintf(
		"https://fapi.binance.com/fapi/v1/premiumIndex?symbol=%s",
		url.QueryEscape(symbol),
	)
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return LiveBasisPoint{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return LiveBasisPoint{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return LiveBasisPoint{}, fmt.Errorf("binance premiumIndex %s HTTP %d: %s", symbol, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	body, err := readBounded(resp.Body)
	if err != nil {
		return LiveBasisPoint{}, fmt.Errorf("read binance premiumIndex %s: %w", symbol, err)
	}
	var raw binancePremiumRaw
	if err := json.Unmarshal(body, &raw); err != nil {
		return LiveBasisPoint{}, fmt.Errorf("decode binance premiumIndex %s: %w", symbol, err)
	}
	mark, err := strconv.ParseFloat(raw.MarkPrice, 64)
	if err != nil {
		return LiveBasisPoint{}, err
	}
	idx, err := strconv.ParseFloat(raw.IndexPrice, 64)
	if err != nil || idx <= 0 {
		return LiveBasisPoint{}, fmt.Errorf("invalid index price for %s", symbol)
	}
	fr, err := strconv.ParseFloat(raw.LastFundingRate, 64)
	if err != nil {
		return LiveBasisPoint{}, fmt.Errorf("binance premiumIndex %s lastFundingRate: %w", symbol, err)
	}
	basisBps := ((mark - idx) / idx) * 10000.0
	return LiveBasisPoint{
		Symbol:          symbol,
		MarkPrice:       mark,
		IndexPrice:      idx,
		LastFundingRate: fr,
		BasisBps:        basisBps,
		TimeMS:          raw.Time,
	}, nil
}
