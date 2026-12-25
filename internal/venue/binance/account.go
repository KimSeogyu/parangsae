package binance

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type spotAccountResp struct {
	Balances []struct {
		Asset  string `json:"asset"`
		Free   string `json:"free"`
		Locked string `json:"locked"`
	} `json:"balances"`
}

type perpPositionWire struct {
	Symbol         string `json:"symbol"`
	PositionAmt    string `json:"positionAmt"`
	EntryPrice     string `json:"entryPrice"`
	InitialMargin  string `json:"initialMargin"`
	IsolatedWallet string `json:"isolatedWallet"`
	Isolated       bool   `json:"isolated"`
}

type perpAccountResp struct {
	Assets []struct {
		Asset         string `json:"asset"`
		WalletBalance string `json:"walletBalance"`
	} `json:"assets"`
	Positions []perpPositionWire `json:"positions"`
}

func (c *Client) QueryAccountState(ctx context.Context, ids []spec.InstrumentID) (execution.AccountBalanceReport, []execution.VenuePositionReport, error) {
	if c.cfg.MarketType == spec.MarketPerp {
		return c.queryPerpAccountState(ctx, ids)
	}
	return c.querySpotAccountState(ctx, ids)
}

func (c *Client) querySpotAccountState(ctx context.Context, ids []spec.InstrumentID) (execution.AccountBalanceReport, []execution.VenuePositionReport, error) {
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: "/api/v3/account", signed: true})
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	if res.statusCode != http.StatusOK {
		return execution.AccountBalanceReport{}, nil, mapHTTPError("spot_account", res, nil, c.cfg.Creds)
	}
	var acct spotAccountResp
	if err := json.Unmarshal(res.body, &acct); err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	bal, pos, err := c.mapSpotAccount(acct, ids)
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	if len(ids) > 0 {
		marks, err := c.fetchSpotMarks(ctx, ids)
		if err != nil {
			return execution.AccountBalanceReport{}, nil, err
		}
		bal.Marks = marks
	}
	return bal, pos, nil
}

func (c *Client) mapSpotAccount(acct spotAccountResp, ids []spec.InstrumentID) (execution.AccountBalanceReport, []execution.VenuePositionReport, error) {
	baseToID := c.spotBaseInstrumentMap(ids)
	bal := execution.AccountBalanceReport{
		Cash:  make(map[spec.AssetID]fixed.Int128),
		Marks: make(map[spec.InstrumentID]execution.MarkReport),
	}
	posByID := make(map[spec.InstrumentID]fixed.Int128)
	for _, b := range acct.Balances {
		total, err := sumFreeLocked(b.Free, b.Locked)
		if err != nil {
			return execution.AccountBalanceReport{}, nil, err
		}
		asset := spec.AssetID(b.Asset)
		if instID, isBase := baseToID[asset]; isBase {
			posByID[instID] = total
			continue
		}
		if !total.IsZero() {
			bal.Cash[asset] = total
		}
	}
	pos := make([]execution.VenuePositionReport, 0, len(posByID))
	for _, id := range c.effectiveIDs(ids) {
		if id.MarketType != spec.MarketSpot {
			continue
		}
		q := posByID[id]
		if q.IsZero() {
			continue
		}
		pos = append(pos, execution.VenuePositionReport{
			InstrumentID: id, SignedQty: q, MarginMode: spec.MarginCashOnly,
		})
	}
	return bal, pos, nil
}

func (c *Client) spotBaseInstrumentMap(ids []spec.InstrumentID) map[spec.AssetID]spec.InstrumentID {
	out := make(map[spec.AssetID]spec.InstrumentID)
	for _, id := range c.effectiveIDs(ids) {
		if id.VenueID != spec.VenueIDBinance || id.MarketType != spec.MarketSpot {
			continue
		}
		if inst, err := c.cfg.Registry.Instrument(id, ""); err == nil && inst.BaseCurrency != "" {
			out[inst.BaseCurrency] = id
		}
	}
	return out
}

func (c *Client) effectiveIDs(ids []spec.InstrumentID) []spec.InstrumentID {
	if len(ids) > 0 {
		return ids
	}
	return c.cfg.Universe
}

func sumFreeLocked(freeRaw, lockedRaw string) (fixed.Int128, error) {
	freeVal, err := parseBinanceDecimal(freeRaw)
	if err != nil {
		return fixed.Int128{}, err
	}
	lockedVal, err := parseBinanceDecimal(lockedRaw)
	if err != nil {
		return fixed.Int128{}, err
	}
	return freeVal.Add(lockedVal)
}

func (c *Client) queryPerpAccountState(ctx context.Context, ids []spec.InstrumentID) (execution.AccountBalanceReport, []execution.VenuePositionReport, error) {
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: "/fapi/v2/account", signed: true})
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	if res.statusCode != http.StatusOK {
		return execution.AccountBalanceReport{}, nil, mapHTTPError("perp_account", res, nil, c.cfg.Creds)
	}
	var acct perpAccountResp
	if err := json.Unmarshal(res.body, &acct); err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	marks, err := c.fetchPerpMarks(ctx, ids)
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	return mapPerpAccount(acct, ids, marks)
}

func mapPerpAccount(acct perpAccountResp, ids []spec.InstrumentID, marks map[spec.InstrumentID]execution.MarkReport) (execution.AccountBalanceReport, []execution.VenuePositionReport, error) {
	cash := make(map[spec.AssetID]fixed.Int128)
	for _, a := range acct.Assets {
		wb, err := parseBinanceDecimal(a.WalletBalance)
		if err != nil {
			return execution.AccountBalanceReport{}, nil, err
		}
		if !wb.IsZero() {
			cash[spec.AssetID(a.Asset)] = wb
		}
	}
	pos, err := collectPerpPositions(acct.Positions, ids, marks)
	if err != nil {
		return execution.AccountBalanceReport{}, nil, err
	}
	return execution.AccountBalanceReport{Cash: cash, Marks: marks}, pos, nil
}

func collectPerpPositions(raw []perpPositionWire, ids []spec.InstrumentID, marks map[spec.InstrumentID]execution.MarkReport) ([]execution.VenuePositionReport, error) {
	filter := makeSymbolFilter(ids, spec.MarketPerp)
	var pos []execution.VenuePositionReport
	for _, p := range raw {
		if len(filter) > 0 && !filter[p.Symbol] {
			continue
		}
		qty, err := parseBinanceDecimal(p.PositionAmt)
		if err != nil {
			return nil, err
		}
		if qty.IsZero() && len(filter) == 0 {
			continue
		}
		rep, err := buildPerpPosReport(p, qty, marks)
		if err != nil {
			return nil, err
		}
		pos = append(pos, rep)
	}
	return pos, nil
}

func buildPerpPosReport(p perpPositionWire, qty fixed.Int128, marks map[spec.InstrumentID]execution.MarkReport) (execution.VenuePositionReport, error) {
	entry, err := parseBinanceDecimal(p.EntryPrice)
	if err != nil {
		return execution.VenuePositionReport{}, err
	}
	im, err := parseBinanceDecimal(p.InitialMargin)
	if err != nil {
		return execution.VenuePositionReport{}, err
	}
	isoLocked, err := parseBinanceDecimal(p.IsolatedWallet)
	if err != nil {
		return execution.VenuePositionReport{}, err
	}
	mode := spec.MarginCross
	if p.Isolated {
		mode = spec.MarginIsolated
	} else {
		isoLocked = fixed.Int128{}
	}
	id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: spec.MarketPerp, NativeSymbol: p.Symbol}
	return execution.VenuePositionReport{
		InstrumentID: id, SignedQty: qty, EntryPrice: entry, MarkPrice: marks[id].Price,
		MarginMode: mode, InitialMargin: im, IsolatedLocked: isoLocked,
	}, nil
}
