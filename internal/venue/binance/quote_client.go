package binance

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const klinePageLimit = 1000

type QuoteClient struct {
	cfg  Config
	http *httpTransport
}

type KlineRangeReq struct {
	InstrumentID spec.InstrumentID
	Interval     string
	FromUs       int64
	ToUs         int64
}

type parsedKlineRow struct {
	openMs  int64
	closeMs int64
	open    fixed.Int128
	high    fixed.Int128
	low     fixed.Int128
	close   fixed.Int128
	volume  fixed.Int128
}

type wireFundingHistory struct {
	Symbol      string `json:"symbol"`
	FundingTime int64  `json:"fundingTime"`
	FundingRate string `json:"fundingRate"`
}

func (q *QuoteClient) BackfillRange(ctx context.Context, fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) ([]execution.FeedEvent, error) {
	ids := sortedInstrumentKeys(fromByInstrumentKind)
	var out []execution.FeedEvent
	for _, id := range ids {
		byKind := fromByInstrumentKind[id]
		for _, kind := range sortedFactKinds(byKind) {
			evs, err := q.backfillInstrumentKind(ctx, kind, KlineRangeReq{
				InstrumentID: id, Interval: q.cfg.BarInterval, FromUs: byKind[kind], ToUs: toUs,
			})
			if err != nil {
				return nil, err
			}
			out = append(out, evs...)
		}
	}
	return out, nil
}

func (q *QuoteClient) backfillInstrumentKind(ctx context.Context, kind timeline.FactKind, req KlineRangeReq) ([]execution.FeedEvent, error) {
	switch kind {
	case timeline.FactBar:
		return q.FetchKlines(ctx, req)
	case timeline.FactMarkIndex:
		if req.InstrumentID.MarketType != spec.MarketPerp {
			return nil, nil
		}
		return q.FetchMarkIndexKlines(ctx, req)
	case timeline.FactFundingRate:
		if req.InstrumentID.MarketType != spec.MarketPerp {
			return nil, nil
		}
		return q.FetchFundingRates(ctx, req.InstrumentID, req.FromUs, req.ToUs)
	default:
		return nil, nil
	}
}

func (q *QuoteClient) FetchKlines(ctx context.Context, req KlineRangeReq) ([]execution.FeedEvent, error) {
	path := "/api/v3/klines"
	board := spec.BoardSPOT
	if req.InstrumentID.MarketType == spec.MarketPerp {
		path = "/fapi/v1/klines"
		board = spec.BoardPERP
	}
	rows, err := q.fetchKlinePages(ctx, path, req)
	if err != nil {
		return nil, err
	}
	cal, err := spec.CalendarByName("24x7")
	if err != nil {
		return nil, err
	}
	out := make([]execution.FeedEvent, 0, len(rows))
	for _, r := range rows {
		var flags uint16
		if r.open.IsZero() || r.volume.IsZero() {
			flags |= timeline.FactFlagBarHalted
		} else {
			flags |= timeline.FactFlagBarVerifiedRaw
		}
		closeUs := r.closeMs * 1000
		ts := timeline.Timestamps{SourceEvent: r.openMs * 1000, SourceAvailable: closeUs, LocalReceived: closeUs}
		bar := timeline.BarPayload{
			Symbol: req.InstrumentID.NativeSymbol, Date: cal.TradingDateAt(closeUs),
			Open: r.open, High: r.high, Low: r.low, Close: r.close, Volume: r.volume, Flags: flags,
		}
		out = append(out, execution.FeedEvent{InstrumentID: req.InstrumentID, Board: board, Fact: timeline.NewBarFact(ts, 0, bar)})
	}
	return out, nil
}

func (q *QuoteClient) FetchMarkIndexKlines(ctx context.Context, req KlineRangeReq) ([]execution.FeedEvent, error) {
	markRows, err := q.fetchKlinePages(ctx, "/fapi/v1/markPriceKlines", req)
	if err != nil {
		return nil, err
	}
	indexRows, err := q.fetchKlinePages(ctx, "/fapi/v1/indexPriceKlines", req)
	if err != nil {
		return nil, err
	}
	indexByOpen := make(map[int64]parsedKlineRow, len(indexRows))
	for _, r := range indexRows {
		indexByOpen[r.openMs] = r
	}
	var out []execution.FeedEvent
	for _, m := range markRows {
		idx, ok := indexByOpen[m.openMs]
		if !ok || m.closeMs != idx.closeMs {
			return nil, fmt.Errorf("%w: mark/index timestamp mismatch for %s at %d", ErrAPIRejected, req.InstrumentID, m.openMs)
		}
		closeUs := m.closeMs * 1000
		ts := timeline.Timestamps{SourceEvent: m.openMs * 1000, SourceAvailable: closeUs, LocalReceived: closeUs}
		f := timeline.NewMarkIndexFact(ts, 0, timeline.MarkIndexPayload{Mark: m.close, Index: idx.close})
		out = append(out, execution.FeedEvent{InstrumentID: req.InstrumentID, Board: spec.BoardPERP, Fact: f})
	}
	return out, nil
}

func (q *QuoteClient) FetchFundingRates(ctx context.Context, id spec.InstrumentID, fromUs, toUs int64) ([]execution.FeedEvent, error) {
	u := url.Values{}
	u.Set("symbol", id.NativeSymbol)
	u.Set("limit", strconv.Itoa(klinePageLimit))
	if fromUs > 0 {
		u.Set("startTime", strconv.FormatInt(fromUs/1000, 10))
	}
	if toUs > 0 {
		u.Set("endTime", strconv.FormatInt(toUs/1000, 10))
	}
	res, err := q.http.do(ctx, restRequest{method: http.MethodGet, path: "/fapi/v1/fundingRate", query: u})
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, mapHTTPError("funding_rate", res, nil, q.cfg.Creds)
	}
	var list []wireFundingHistory
	if err := json.Unmarshal(res.body, &list); err != nil {
		return nil, err
	}
	out := make([]execution.FeedEvent, 0, len(list))
	for _, item := range list {
		rate, err := parseBinanceDecimal(item.FundingRate)
		if err != nil {
			return nil, err
		}
		tsUs := item.FundingTime * 1000
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
		out = append(out, execution.FeedEvent{InstrumentID: id, Board: spec.BoardPERP, Fact: timeline.NewFundingRateFact(ts, 0, rate, fixed.Int128{})})
	}
	return out, nil
}

func (q *QuoteClient) fetchKlinePages(ctx context.Context, path string, req KlineRangeReq) ([]parsedKlineRow, error) {
	iv := req.Interval
	if iv == "" {
		iv = "1m"
	}
	startMs := max(int64(0), req.FromUs/1000)
	endMs := req.ToUs / 1000
	var out []parsedKlineRow
	for {
		batch, err := q.fetchSingleKlinePage(ctx, path, klinePageReq{
			symbol: req.InstrumentID.NativeSymbol, interval: iv, startMs: startMs, endMs: endMs,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < klinePageLimit {
			break
		}
		nextStart := batch[len(batch)-1].closeMs + 1
		if nextStart <= startMs {
			break
		}
		startMs = nextStart
	}
	return out, nil
}

type klinePageReq struct {
	symbol   string
	interval string
	startMs  int64
	endMs    int64
}

func (q *QuoteClient) fetchSingleKlinePage(ctx context.Context, path string, r klinePageReq) ([]parsedKlineRow, error) {
	u := url.Values{}
	u.Set("symbol", r.symbol)
	if strings.HasSuffix(path, "indexPriceKlines") {
		u.Set("pair", r.symbol)
	}
	u.Set("interval", r.interval)
	u.Set("limit", strconv.Itoa(klinePageLimit))
	if r.startMs > 0 {
		u.Set("startTime", strconv.FormatInt(r.startMs, 10))
	}
	if r.endMs > 0 {
		u.Set("endTime", strconv.FormatInt(r.endMs, 10))
	}
	res, err := q.http.do(ctx, restRequest{method: http.MethodGet, path: path, query: u})
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, mapHTTPError("klines", res, nil, q.cfg.Creds)
	}
	var raw [][]json.RawMessage
	if err := json.Unmarshal(res.body, &raw); err != nil {
		return nil, err
	}
	rows := make([]parsedKlineRow, 0, len(raw))
	for _, entry := range raw {
		row, err := decodeKlineTuple(entry)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func decodeKlineTuple(entry []json.RawMessage) (parsedKlineRow, error) {
	if len(entry) < 7 {
		return parsedKlineRow{}, fmt.Errorf("%w: kline tuple len=%d", ErrAPIRejected, len(entry))
	}
	var openMs, closeMs int64
	if err := json.Unmarshal(entry[0], &openMs); err != nil {
		return parsedKlineRow{}, err
	}
	if err := json.Unmarshal(entry[6], &closeMs); err != nil {
		return parsedKlineRow{}, err
	}
	vals := make([]fixed.Int128, 5)
	for i := range 5 {
		var s string
		if err := json.Unmarshal(entry[i+1], &s); err != nil {
			return parsedKlineRow{}, err
		}
		v, err := parseBinanceDecimal(s)
		if err != nil {
			return parsedKlineRow{}, err
		}
		vals[i] = v
	}
	return parsedKlineRow{
		openMs: openMs, closeMs: closeMs,
		open: vals[0], high: vals[1], low: vals[2], close: vals[3], volume: vals[4],
	}, nil
}

func sortedInstrumentKeys(m map[spec.InstrumentID]map[timeline.FactKind]int64) []spec.InstrumentID {
	keys := make([]spec.InstrumentID, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b spec.InstrumentID) int {
		return cmp.Compare(a.String(), b.String())
	})
	return keys
}

func sortedFactKinds(m map[timeline.FactKind]int64) []timeline.FactKind {
	keys := make([]timeline.FactKind, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
