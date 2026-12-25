package kis

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type kisDailyRawRow struct {
	StckBsopDate string `json:"stck_bsop_date"`
	StckOprc     string `json:"stck_oprc"`
	StckHgpr     string `json:"stck_hgpr"`
	StckLwpr     string `json:"stck_lwpr"`
	StckClpr     string `json:"stck_clpr"`
	AcmlVol      string `json:"acml_vol"`
}

type kisDailyResp struct {
	RtCd    string           `json:"rt_cd"`
	Msg1    string           `json:"msg1"`
	Output2 []kisDailyRawRow `json:"output2"`
}

type kisDailyRow struct {
	Date   timeline.Date
	Open   fixed.Int128
	High   fixed.Int128
	Low    fixed.Int128
	Close  fixed.Int128
	Volume fixed.Int128
}

type dailyChartQuery struct {
	symbol    string
	queryFrom timeline.Date
	toDate    timeline.Date
	adjFlag   string
}

func (c *client) fetchDailyChart(ctx context.Context, cq dailyChartQuery) (*kisDailyResp, error) {
	q := url.Values{}
	q.Set("FID_COND_MRKT_DIV_CODE", "J")
	q.Set("FID_INPUT_ISCD", cq.symbol)
	q.Set("FID_INPUT_DATE_1", cq.queryFrom.Compact())
	q.Set("FID_INPUT_DATE_2", cq.toDate.Compact())
	q.Set("FID_PERIOD_DIV_CODE", "D")
	q.Set("FID_ORG_ADJ_PRC", cq.adjFlag)
	u := strings.TrimRight(c.cfg.baseURL, "/") + quotationsPathPrefix + "inquire-daily-itemchartprice?" + q.Encode()
	res, err := c.getReadOnly(ctx, u, "FHKST03010100", "")
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, c.apiErrorWithToken("chart", res)
	}
	var out kisDailyResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return nil, err
	}
	if out.RtCd != "0" {
		return nil, fmt.Errorf("%w: %s", ErrAPIRejected, c.scrubWithToken(out.Msg1, res.token))
	}
	return &out, nil
}

func parseDailyChartRow(symbol string, row kisDailyRawRow) (kisDailyRow, bool, error) {
	dateStr := strings.TrimSpace(row.StckBsopDate)
	if dateStr == "" {
		return kisDailyRow{}, false, nil
	}
	dt, err := timeline.ParseDate(dateStr)
	if err != nil {
		return kisDailyRow{}, false, fmt.Errorf("kis chart %s %s: %w", symbol, dateStr, err)
	}
	po, err := parseKISPrice(row.StckOprc)
	if err != nil {
		return kisDailyRow{}, false, fmt.Errorf("kis chart %s %s open: %w", symbol, dateStr, err)
	}
	ph, err := parseKISPrice(row.StckHgpr)
	if err != nil {
		return kisDailyRow{}, false, fmt.Errorf("kis chart %s %s high: %w", symbol, dateStr, err)
	}
	pl, err := parseKISPrice(row.StckLwpr)
	if err != nil {
		return kisDailyRow{}, false, fmt.Errorf("kis chart %s %s low: %w", symbol, dateStr, err)
	}
	pc, err := parseKISPrice(row.StckClpr)
	if err != nil {
		return kisDailyRow{}, false, fmt.Errorf("kis chart %s %s close: %w", symbol, dateStr, err)
	}
	qv, err := parseKISQty(row.AcmlVol)
	if err != nil {
		return kisDailyRow{}, false, fmt.Errorf("kis chart %s %s volume: %w", symbol, dateStr, err)
	}
	return kisDailyRow{Date: dt, Open: po, High: ph, Low: pl, Close: pc, Volume: qv}, true, nil
}

type dailyPage struct {
	rows           int
	oldest, newest timeline.Date
}

func mergeDailyPage(symbol string, rawRows []kisDailyRawRow, rowsByDate map[int]kisDailyRow) (dailyPage, error) {
	var page dailyPage
	for _, row := range rawRows {
		parsed, ok, err := parseDailyChartRow(symbol, row)
		if err != nil {
			return dailyPage{}, err
		}
		if !ok {
			continue
		}
		page.rows++
		if page.oldest.IsZero() || parsed.Date.Before(page.oldest) {
			page.oldest = parsed.Date
		}
		if parsed.Date.After(page.newest) {
			page.newest = parsed.Date
		}
		key := parsed.Date.Int()
		if prev, exists := rowsByDate[key]; exists && prev != parsed {
			return dailyPage{}, fmt.Errorf("kis chart %s %s: conflicting duplicate OHLCV row", symbol, parsed.Date.ISO())
		}
		rowsByDate[key] = parsed
	}
	return page, nil
}

func (c *client) fetchDailySeries(ctx context.Context, cq dailyChartQuery) (map[int]kisDailyRow, error) {
	maxPages := int(cq.toDate.DaysSince(cq.queryFrom))/50 + 16
	rowsByDate := make(map[int]kisDailyRow)
	next := cq
	for range maxPages {
		resp, err := c.fetchDailyChart(ctx, next)
		if err != nil {
			return nil, err
		}
		page, err := mergeDailyPage(cq.symbol, resp.Output2, rowsByDate)
		if err != nil {
			return nil, err
		}
		if next != cq && page.newest != next.toDate {
			return nil, fmt.Errorf("kis chart %s: the page ending %s does not repeat the row of that day, so it cannot be joined to the page before", cq.symbol, next.toDate.ISO())
		}
		if page.rows < 100 || !page.oldest.After(cq.queryFrom) {
			return rowsByDate, nil
		}
		if !page.oldest.Before(next.toDate) {
			return nil, fmt.Errorf("kis chart %s: pagination stalled at %s", cq.symbol, next.toDate.ISO())
		}
		next.toDate = page.oldest
	}
	return nil, fmt.Errorf("kis chart %s: exceeded max pagination pages (%d)", cq.symbol, maxPages)
}

func validateDualOHLCVRequest(req DualOHLCVRequest) error {
	if err := validateKRXSymbol(req.Symbol); err != nil {
		return err
	}
	if !isKRXBoard(req.Board) {
		return fmt.Errorf("kis: unsupported KRX board %q", req.Board)
	}
	if req.FromDate.IsZero() || req.ToDate.IsZero() || req.FromDate.After(req.ToDate) {
		return fmt.Errorf("kis: invalid date range %s..%s", req.FromDate.ISO(), req.ToDate.ISO())
	}
	return nil
}

func buildDualDailyBars(req DualOHLCVRequest, rawByDate, adjByDate map[int]kisDailyRow) ([]DualDailyBar, error) {
	keys := make([]int, 0, len(rawByDate))
	for k := range rawByDate {
		keys = append(keys, k)
	}
	sort.Ints(keys)

	bars := make([]DualDailyBar, 0, len(keys))
	var prevClose fixed.Int128
	for _, k := range keys {
		row := rawByDate[k]
		if row.Date.After(req.ToDate) {
			continue
		}
		if row.Date.Before(req.FromDate) {
			if !row.Close.IsZero() {
				prevClose = row.Close
			}
			continue
		}
		bar, err := buildSingleDualBar(req, row, adjByDate[k], prevClose)
		if err != nil {
			return nil, err
		}
		bars = append(bars, bar)
		if !row.Close.IsZero() {
			prevClose = row.Close
		}
	}
	return bars, nil
}

func buildSingleDualBar(req DualOHLCVRequest, row, adjRow kisDailyRow, prevClose fixed.Int128) (DualDailyBar, error) {
	isHalted := row.Volume.IsZero()
	ohlcValid := isValidOHLC(row)
	if (isHalted && row.High.Cmp(row.Low) < 0) || (!isHalted && !ohlcValid) {
		return DualDailyBar{}, fmt.Errorf("kis chart %s %s: invalid OHLC bounds", req.Symbol, row.Date.ISO())
	}
	hasAdj := !adjRow.Date.IsZero()
	adjOHLCValid := hasAdj && isValidOHLC(adjRow)
	var adjClose fixed.Int128
	if adjOHLCValid {
		adjClose = adjRow.Close
	}
	var flags uint16
	if isHalted {
		flags |= timeline.FactFlagBarHalted
	}
	if adjOHLCValid && !isHalted && ohlcValid {
		flags |= timeline.FactFlagBarVerifiedRaw
	}
	return DualDailyBar{
		Bar: timeline.BarPayload{
			Symbol:    req.Symbol,
			Date:      row.Date,
			Open:      row.Open,
			High:      row.High,
			Low:       row.Low,
			Close:     row.Close,
			PrevClose: prevClose,
			Volume:    row.Volume,
			Flags:     flags,
		},
		AdjClose: adjClose,
	}, nil
}

func (c *client) fetchDailyDualOHLCV(ctx context.Context, req DualOHLCVRequest) ([]DualDailyBar, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateDualOHLCVRequest(req); err != nil {
		return nil, err
	}
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		return nil, err
	}
	queryFrom := cal.AddTradingDays(req.FromDate, -5)
	rawByDate, err := c.fetchDailySeries(ctx, dailyChartQuery{symbol: req.Symbol, queryFrom: queryFrom, toDate: req.ToDate, adjFlag: "1"})
	if err != nil {
		return nil, err
	}
	adjByDate, err := c.fetchDailySeries(ctx, dailyChartQuery{symbol: req.Symbol, queryFrom: queryFrom, toDate: req.ToDate, adjFlag: "0"})
	if err != nil {
		return nil, err
	}
	return buildDualDailyBars(req, rawByDate, adjByDate)
}

func isValidOHLC(row kisDailyRow) bool {
	return row.Open.Sign() > 0 &&
		row.High.Sign() > 0 &&
		row.Low.Sign() > 0 &&
		row.Close.Sign() > 0 &&
		row.Low.Cmp(row.Open) <= 0 &&
		row.Open.Cmp(row.High) <= 0 &&
		row.Low.Cmp(row.Close) <= 0 &&
		row.Close.Cmp(row.High) <= 0
}
