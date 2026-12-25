package hyperliquid

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type wirePositionFields struct {
	Coin          string `json:"coin"`
	Szi           string `json:"szi"`
	EntryPx       string `json:"entryPx"`
	UnrealizedPnl string `json:"unrealizedPnl"`
	MarginUsed    string `json:"marginUsed"`
	Leverage      struct {
		Type string `json:"type"`
	} `json:"leverage"`
}

type wireClearinghouseResp struct {
	CrossMarginSummary struct {
		AccountValue string `json:"accountValue"`
	} `json:"crossMarginSummary"`
	AssetPositions []struct {
		Position wirePositionFields `json:"position"`
	} `json:"assetPositions"`
}

type hlPosArgs struct {
	pos      wirePositionFields
	dex      string
	isolated bool
	marks    map[spec.InstrumentID]execution.MarkReport
	filter   map[spec.InstrumentID]bool
	allowFn  func(spec.InstrumentID, string) bool
}

func (c *Client) QueryAccountState(ctx context.Context, ids []spec.InstrumentID) (execution.AccountBalanceReport, []execution.VenuePositionReport, error) {
	dexList, err := c.loadAllDexMetas(ctx, ids)
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	c.cacheDexMetas(dexList)
	marks, err := c.extractMarksFromDexList(dexList, ids)
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	ch, err := c.fetchClearinghouse(ctx, "")
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	bal, pos, err := c.mapMainClearinghouse(ch, marks, ids)
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	for _, dm := range dexList {
		if dm.dexName == "" {
			continue
		}
		hch, err := c.fetchClearinghouse(ctx, dm.dexName)
		if err != nil {
			return execution.AccountBalanceReport{}, nil, err
		}
		hPos, err := c.mapHIP3Clearinghouse(hch, dm.dexName, marks, ids)
		if err != nil {
			return execution.AccountBalanceReport{}, nil, err
		}
		pos = append(pos, hPos...)
	}
	return bal, pos, nil
}

func (c *Client) fetchClearinghouse(ctx context.Context, dex string) (wireClearinghouseResp, error) {
	reqMap := map[string]string{"type": "clearinghouseState", "user": c.cfg.Creds.TradingAddress()}
	if dex != "" {
		reqMap["dex"] = dex
	}
	rawReq, _ := json.Marshal(reqMap)
	res, err := c.http.postInfo(ctx, rawReq)
	if err != nil {
		return wireClearinghouseResp{}, err
	}
	var out wireClearinghouseResp
	if err := json.Unmarshal(res.body, &out); err != nil {
		return wireClearinghouseResp{}, err
	}
	return out, nil
}

func (c *Client) mapMainClearinghouse(ch wireClearinghouseResp, marks map[spec.InstrumentID]execution.MarkReport, ids []spec.InstrumentID) (execution.AccountBalanceReport, []execution.VenuePositionReport, error) {
	acctVal, err := parseHyperDecimal(ch.CrossMarginSummary.AccountValue)
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	var crossUPL fixed.Int128
	filter := makeIDFilter(ids)
	var pos []execution.VenuePositionReport
	for _, ap := range ch.AssetPositions {
		p := ap.Position
		isolated := strings.EqualFold(p.Leverage.Type, "isolated")
		if !isolated {
			upnl, err := parseHyperDecimal(p.UnrealizedPnl)
			if err != nil {
				return execution.AccountBalanceReport{}, nil, err
			}
			crossUPL, _ = crossUPL.Add(upnl)
		}
		rep, keep, err := buildHLPosReport(hlPosArgs{pos: p, isolated: isolated, marks: marks, filter: filter, allowFn: c.allowCoinForDex})
		if err != nil {
			return execution.AccountBalanceReport{}, nil, err
		}
		if keep {
			pos = append(pos, rep)
		}
	}
	crossCash, err := acctVal.Sub(crossUPL)
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	return execution.AccountBalanceReport{
		Cash:  map[spec.AssetID]fixed.Int128{spec.AssetUSDC: crossCash},
		Marks: marks,
	}, pos, nil
}

func (c *Client) mapHIP3Clearinghouse(ch wireClearinghouseResp, dex string, marks map[spec.InstrumentID]execution.MarkReport, ids []spec.InstrumentID) ([]execution.VenuePositionReport, error) {
	filter := makeIDFilter(ids)
	var pos []execution.VenuePositionReport
	for _, ap := range ch.AssetPositions {
		rep, keep, err := buildHLPosReport(hlPosArgs{pos: ap.Position, dex: dex, isolated: true, marks: marks, filter: filter, allowFn: c.allowCoinForDex})
		if err != nil {
			return nil, err
		}
		if keep {
			pos = append(pos, rep)
		}
	}
	return pos, nil
}

func buildHLPosReport(a hlPosArgs) (execution.VenuePositionReport, bool, error) {
	p := a.pos
	qty, err := parseHyperDecimal(p.Szi)
	if err != nil {
		return execution.VenuePositionReport{}, false, err
	}
	if qty.IsZero() {
		return execution.VenuePositionReport{}, false, nil
	}
	id := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: stripDexPrefix(p.Coin, a.dex)}
	if len(a.filter) > 0 && !a.filter[id] {
		return execution.VenuePositionReport{}, false, nil
	}
	if a.allowFn != nil && !a.allowFn(id, a.dex) {
		return execution.VenuePositionReport{}, false, nil
	}
	entry, err := parseHyperDecimal(p.EntryPx)
	if err != nil {
		return execution.VenuePositionReport{}, false, err
	}
	marginUsed, err := parseHyperDecimal(p.MarginUsed)
	if err != nil {
		return execution.VenuePositionReport{}, false, err
	}
	mode := spec.MarginCross
	var isoLocked fixed.Int128
	if a.isolated {
		mode = spec.MarginIsolated
		isoLocked = marginUsed
	}
	return execution.VenuePositionReport{
		InstrumentID: id, SignedQty: qty, EntryPrice: entry, MarkPrice: a.marks[id].Price,
		MarginMode: mode, InitialMargin: marginUsed, IsolatedLocked: isoLocked,
	}, true, nil
}

func (c *Client) extractMarksFromDexList(dexList []parsedDexMeta, ids []spec.InstrumentID) (map[spec.InstrumentID]execution.MarkReport, error) {
	filter := makeIDFilter(ids)
	out := make(map[spec.InstrumentID]execution.MarkReport)
	for _, dm := range dexList {
		if err := c.appendDexMarks(out, dm, filter); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *Client) appendDexMarks(out map[spec.InstrumentID]execution.MarkReport, dm parsedDexMeta, filter map[spec.InstrumentID]bool) error {
	for idx, coin := range dm.meta.Universe {
		if idx >= len(dm.ctxs) {
			continue
		}
		id := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: stripDexPrefix(coin.Name, dm.dexName)}
		if !c.shouldIncludeCoin(id, dm.dexName, filter) {
			continue
		}
		markPx, err := parseHyperDecimal(dm.ctxs[idx].MarkPx)
		if err != nil {
			return err
		}
		oraclePx, err := parseHyperDecimal(dm.ctxs[idx].OraclePx)
		if err != nil {
			return err
		}
		out[id] = execution.MarkReport{Price: markPx, IndexPrice: oraclePx}
	}
	return nil
}
