package hyperliquid

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type backfillReq struct {
	id     spec.InstrumentID
	coin   string
	fromUs int64
	toUs   int64
}

func (f *WSFeed) BackfillRange(ctx context.Context, fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) ([]execution.FeedEvent, error) {
	ids := sortedIDKeys(fromByInstrumentKind)
	var out []execution.FeedEvent
	for _, id := range ids {
		byKind := fromByInstrumentKind[id]
		coin := f.wireCoinForID(id)
		for _, kind := range sortedKindKeys(byKind) {
			evs, err := f.backfillKind(ctx, kind, backfillReq{id: id, coin: coin, fromUs: byKind[kind], toUs: toUs})
			if err != nil {
				return nil, err
			}
			out = append(out, evs...)
		}
	}
	return out, nil
}

func (f *WSFeed) backfillKind(ctx context.Context, kind timeline.FactKind, r backfillReq) ([]execution.FeedEvent, error) {
	switch kind {
	case timeline.FactBar:
		return f.fetchCandleSnapshot(ctx, r)
	case timeline.FactFundingRate:
		return f.fetchFundingHistory(ctx, r)
	default:
		return nil, nil
	}
}

func (f *WSFeed) fetchCandleSnapshot(ctx context.Context, r backfillReq) ([]execution.FeedEvent, error) {
	body, _ := json.Marshal(map[string]any{
		"type": "candleSnapshot",
		"req": map[string]any{
			"coin":      r.coin,
			"interval":  f.client.cfg.BarInterval,
			"startTime": r.fromUs / 1000,
			"endTime":   r.toUs / 1000,
		},
	})
	res, err := f.client.http.postInfo(ctx, body)
	if err != nil {
		return nil, err
	}
	var rows []wireCandle
	if err := json.Unmarshal(res.body, &rows); err != nil {
		return nil, err
	}
	out := make([]execution.FeedEvent, 0, len(rows))
	for _, row := range rows {
		row.Symbol = r.id.NativeSymbol
		ev, err := f.candleToFeedEvent(row)
		if err != nil {
			return nil, err
		}
		ev.InstrumentID = r.id
		out = append(out, ev)
	}
	return out, nil
}

func (f *WSFeed) fetchFundingHistory(ctx context.Context, r backfillReq) ([]execution.FeedEvent, error) {
	reqMap := map[string]any{"type": "fundingHistory", "coin": r.coin, "startTime": r.fromUs / 1000}
	if r.toUs > 0 {
		reqMap["endTime"] = r.toUs / 1000
	}
	body, _ := json.Marshal(reqMap)
	res, err := f.client.http.postInfo(ctx, body)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Coin        string `json:"coin"`
		FundingRate string `json:"fundingRate"`
		Time        int64  `json:"time"`
	}
	if err := json.Unmarshal(res.body, &rows); err != nil {
		return nil, err
	}
	out := make([]execution.FeedEvent, 0, len(rows))
	for _, row := range rows {
		rate, err := parseHyperDecimal(row.FundingRate)
		if err != nil {
			return nil, err
		}
		tsUs := row.Time * 1000
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs}
		out = append(out, execution.FeedEvent{
			InstrumentID: r.id, Board: spec.BoardPERP, Fact: timeline.NewFundingRateFact(ts, 0, rate, fixed.Int128{}),
		})
	}
	return out, nil
}

func sortedIDKeys(m map[spec.InstrumentID]map[timeline.FactKind]int64) []spec.InstrumentID {
	keys := make([]spec.InstrumentID, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b spec.InstrumentID) int {
		return cmp.Compare(a.String(), b.String())
	})
	return keys
}

func sortedKindKeys(m map[timeline.FactKind]int64) []timeline.FactKind {
	keys := make([]timeline.FactKind, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
