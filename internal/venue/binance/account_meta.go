package binance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type wireExchangeInfo struct {
	Symbols []wireSymbolInfo `json:"symbols"`
}

type wireSymbolInfo struct {
	Symbol      string             `json:"symbol"`
	Status      string             `json:"status"`
	QuoteAsset  string             `json:"quoteAsset"`
	MarginAsset string             `json:"marginAsset"`
	Filters     []wireSymbolFilter `json:"filters"`
}

type wireSymbolFilter struct {
	FilterType  string `json:"filterType"`
	TickSize    string `json:"tickSize"`
	StepSize    string `json:"stepSize"`
	MinNotional string `json:"minNotional"`
	Notional    string `json:"notional"`
}

type wireBracketEntry struct {
	InitialLeverage  int64  `json:"initialLeverage"`
	NotionalCap      string `json:"notionalCap"`
	MaintMarginRatio string `json:"maintMarginRatio"`
	Cum              string `json:"cum"`
}

type wireLeverageBracket struct {
	Symbol   string             `json:"symbol"`
	Brackets []wireBracketEntry `json:"brackets"`
}

type symbolFilterBounds struct {
	tickSize    fixed.Int128
	lotStep     fixed.Int128
	minNotional fixed.Int128
}

func (c *Client) FetchVenueMeta(ctx context.Context, ids []spec.InstrumentID) (execution.VenueMetaSnapshot, error) {
	path := "/api/v3/exchangeInfo"
	if c.cfg.MarketType == spec.MarketPerp {
		path = "/fapi/v1/exchangeInfo"
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: path})
	if err != nil {
		return execution.VenueMetaSnapshot{}, err
	}
	if res.statusCode != http.StatusOK {
		return execution.VenueMetaSnapshot{}, mapHTTPError("exchange_info", res, nil, c.cfg.Creds)
	}
	var info wireExchangeInfo
	if err := json.Unmarshal(res.body, &info); err != nil {
		return execution.VenueMetaSnapshot{}, err
	}
	brackets, err := c.fetchPerpBracketsIfNeeded(ctx, ids)
	if err != nil {
		return execution.VenueMetaSnapshot{}, err
	}
	return buildVenueMetaSnapshot(info, brackets, c.cfg.MarketType, ids)
}

func (c *Client) fetchPerpBracketsIfNeeded(ctx context.Context, ids []spec.InstrumentID) (map[string]wireLeverageBracket, error) {
	if c.cfg.MarketType != spec.MarketPerp {
		return nil, nil
	}
	q := url.Values{}
	if len(ids) == 1 {
		q.Set("symbol", ids[0].NativeSymbol)
	}
	res, err := c.http.do(ctx, restRequest{method: http.MethodGet, path: "/fapi/v1/leverageBracket", query: q, signed: true})
	if err != nil {
		return nil, err
	}
	if res.statusCode != http.StatusOK {
		return nil, mapHTTPError("leverage_bracket", res, nil, c.cfg.Creds)
	}
	return decodeLeverageBrackets(res.body)
}

func decodeLeverageBrackets(body []byte) (map[string]wireLeverageBracket, error) {
	var list []wireLeverageBracket
	if err := json.Unmarshal(body, &list); err == nil {
		out := make(map[string]wireLeverageBracket, len(list))
		for _, item := range list {
			out[item.Symbol] = item
		}
		return out, nil
	}
	var one wireLeverageBracket
	if err := json.Unmarshal(body, &one); err != nil {
		return nil, err
	}
	return map[string]wireLeverageBracket{one.Symbol: one}, nil
}

func buildVenueMetaSnapshot(info wireExchangeInfo, brackets map[string]wireLeverageBracket, marketType spec.MarketType, ids []spec.InstrumentID) (execution.VenueMetaSnapshot, error) {
	filter := makeSymbolFilter(ids, marketType)
	snap := execution.VenueMetaSnapshot{
		Listings: make(map[spec.InstrumentID]spec.ListingSpec),
		Tradable: make(map[spec.InstrumentID]bool),
	}
	for _, s := range info.Symbols {
		if len(filter) > 0 && !filter[s.Symbol] {
			continue
		}
		id := spec.InstrumentID{VenueID: spec.VenueIDBinance, MarketType: marketType, NativeSymbol: s.Symbol}
		listing, err := wireSymbolToListing(id, s, brackets[s.Symbol])
		if err != nil {
			return execution.VenueMetaSnapshot{}, err
		}
		snap.Listings[id] = listing
		snap.Tradable[id] = s.Status == "TRADING"
	}
	return snap, nil
}

func wireSymbolToListing(id spec.InstrumentID, s wireSymbolInfo, br wireLeverageBracket) (spec.ListingSpec, error) {
	bounds, err := extractSymbolFilters(s.Filters)
	if err != nil {
		return spec.ListingSpec{}, fmt.Errorf("%s filters: %w", id, err)
	}
	tiers, err := convertBracketsToTiers(br)
	if err != nil {
		return spec.ListingSpec{}, fmt.Errorf("%s brackets: %w", id, err)
	}
	marginAsset := spec.AssetID(s.MarginAsset)
	if marginAsset == "" {
		marginAsset = spec.AssetID(s.QuoteAsset)
	}
	return spec.ListingSpec{
		InstrumentID: id,
		QuoteAsset:   spec.AssetID(s.QuoteAsset),
		MarginAsset:  marginAsset,
		TickTable:    []spec.TickBand{{MinPrice: fixed.Int128{}, TickSize: bounds.tickSize}},
		LotStep:      bounds.lotStep,
		MinNotional:  bounds.minNotional,
		MarginTiers:  tiers,
	}, nil
}

func extractSymbolFilters(filters []wireSymbolFilter) (symbolFilterBounds, error) {
	var b symbolFilterBounds
	for _, f := range filters {
		var err error
		switch f.FilterType {
		case "PRICE_FILTER":
			b.tickSize, err = parseBinanceDecimal(f.TickSize)
		case "LOT_SIZE":
			b.lotStep, err = parseBinanceDecimal(f.StepSize)
		case "NOTIONAL", "MIN_NOTIONAL":
			raw := f.MinNotional
			if raw == "" {
				raw = f.Notional
			}
			b.minNotional, err = parseBinanceDecimal(raw)
		}
		if err != nil {
			return symbolFilterBounds{}, err
		}
	}
	return b, nil
}

func convertBracketsToTiers(br wireLeverageBracket) ([]spec.MarginTier, error) {
	if len(br.Brackets) == 0 {
		return nil, nil
	}
	tiers := make([]spec.MarginTier, 0, len(br.Brackets))
	for _, b := range br.Brackets {
		tier, err := convertOneBracket(b)
		if err != nil {
			return nil, err
		}
		tiers = append(tiers, tier)
	}
	slices.SortFunc(tiers, func(a, b spec.MarginTier) int {
		return a.MaxNotional.Cmp(b.MaxNotional)
	})
	return tiers, nil
}

func convertOneBracket(b wireBracketEntry) (spec.MarginTier, error) {
	maxNotional, err := parseBinanceDecimal(b.NotionalCap)
	if err != nil {
		return spec.MarginTier{}, err
	}
	maxLev, err := fixed.Int128FromInt(b.InitialLeverage)
	if err != nil || maxLev.Sign() <= 0 {
		return spec.MarginTier{}, fmt.Errorf("invalid initialLeverage %d", b.InitialLeverage)
	}
	imrRaw, err := fixed.Int128FromRaw(fixed.BpsDenom).MulDivCeil(fixed.ScaleInt128, maxLev)
	if err != nil {
		return spec.MarginTier{}, err
	}
	imrVal, err := imrRaw.RawToInt64()
	if err != nil {
		return spec.MarginTier{}, err
	}
	mmrDec, err := parseBinanceDecimal(b.MaintMarginRatio)
	if err != nil {
		return spec.MarginTier{}, err
	}
	mmrScaled, err := mmrDec.MulDivCeil(fixed.Int128FromRaw(fixed.BpsDenom), fixed.ScaleInt128)
	if err != nil {
		return spec.MarginTier{}, err
	}
	mmrVal, err := mmrScaled.RawToInt64()
	if err != nil {
		return spec.MarginTier{}, err
	}
	maintAmt, err := parseBinanceDecimal(b.Cum)
	if err != nil {
		return spec.MarginTier{}, err
	}
	return spec.MarginTier{
		MaxNotional: maxNotional, IMRBps: fixed.MustBps(imrVal), MMRBps: fixed.MustBps(mmrVal),
		MaintenanceAmount: maintAmt, MaxLeverage: maxLev,
	}, nil
}
