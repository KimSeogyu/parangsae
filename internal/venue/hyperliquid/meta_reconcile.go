package hyperliquid

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func (c *Client) ServerTimeMs(ctx context.Context) (int64, error) {
	res, err := c.http.postInfo(ctx, []byte(`{"type":"exchangeStatus"}`))
	if err != nil {
		return 0, err
	}
	var payload struct {
		Time       int64 `json:"time"`
		ServerTime int64 `json:"serverTime"`
	}
	if err := json.Unmarshal(res.body, &payload); err == nil {
		if payload.Time > 0 {
			return payload.Time, nil
		}
		if payload.ServerTime > 0 {
			return payload.ServerTime, nil
		}
	}
	if res.headerDateMs > 0 {
		return res.headerDateMs, nil
	}
	return 0, fmt.Errorf("%w: remote server timestamp unavailable", ErrAPIRejected)
}

func (c *Client) FetchVenueMeta(ctx context.Context, ids []spec.InstrumentID) (execution.VenueMetaSnapshot, error) {
	dexList, err := c.loadAllDexMetas(ctx, ids)
	if err != nil {
		return execution.VenueMetaSnapshot{}, err
	}
	c.cacheDexMetas(dexList)
	return c.buildVenueMetaSnapshot(dexList, ids)
}

func (c *Client) loadAllDexMetas(ctx context.Context, ids []spec.InstrumentID) ([]parsedDexMeta, error) {
	l1Res, err := c.http.postInfo(ctx, []byte(`{"type":"metaAndAssetCtxs"}`))
	if err != nil {
		return nil, err
	}
	l1, err := decodeMetaAndAssetCtxs(l1Res.body)
	if err != nil {
		return nil, err
	}
	out := []parsedDexMeta{l1}
	if !c.needsHIP3Dexs(l1.meta, ids) {
		return out, nil
	}
	dexes, err := c.fetchDexIndexMap(ctx)
	if err != nil {
		return nil, err
	}
	for _, dexName := range c.targetHIP3DexNames(dexes, ids) {
		dexIdx, ok := dexes[dexName]
		if !ok {
			continue
		}
		dm, err := c.fetchHIP3DexMeta(ctx, dexName, dexIdx)
		if err != nil {
			return nil, err
		}
		out = append(out, dm)
	}
	return out, nil
}

func (c *Client) needsHIP3Dexs(l1 wireMetaSection, ids []spec.InstrumentID) bool {
	if c.cfg.HIP3Dex != "" || len(c.cfg.DexByInstrument) > 0 {
		return true
	}
	known := make(map[string]bool, len(l1.Universe))
	for _, u := range l1.Universe {
		known[u.Name] = true
	}
	for _, id := range c.effectiveIDs(ids) {
		if !known[id.NativeSymbol] {
			return true
		}
	}
	return false
}

func (c *Client) fetchDexIndexMap(ctx context.Context) (map[string]int, error) {
	res, err := c.http.postInfo(ctx, []byte(`{"type":"perpDexs"}`))
	if err != nil {
		return nil, err
	}
	return decodePerpDexs(res.body)
}

func (c *Client) targetHIP3DexNames(dexes map[string]int, ids []spec.InstrumentID) []string {
	seen := make(map[string]bool)
	if c.cfg.HIP3Dex != "" {
		seen[c.cfg.HIP3Dex] = true
	}
	for _, id := range c.effectiveIDs(ids) {
		if d := c.cfg.DexByInstrument[id]; d != "" {
			seen[d] = true
		}
	}
	if len(seen) == 0 {
		for name := range dexes {
			seen[name] = true
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func (c *Client) fetchHIP3DexMeta(ctx context.Context, dexName string, dexIdx int) (parsedDexMeta, error) {
	reqBody, _ := json.Marshal(struct {
		Type string `json:"type"`
		Dex  string `json:"dex"`
	}{Type: "metaAndAssetCtxs", Dex: dexName})
	res, err := c.http.postInfo(ctx, reqBody)
	if err != nil {
		return parsedDexMeta{}, err
	}
	dm, err := decodeMetaAndAssetCtxs(res.body)
	if err != nil {
		return parsedDexMeta{}, err
	}
	dm.dexName = dexName
	dm.dexIdx = dexIdx
	return dm, nil
}

func (c *Client) cacheDexMetas(dexList []parsedDexMeta) {
	c.metaMu.Lock()
	defer c.metaMu.Unlock()
	for _, dm := range dexList {
		c.cacheOneDexMetaLocked(dm)
	}
}

func (c *Client) cacheOneDexMetaLocked(dm parsedDexMeta) {
	isHIP3 := dm.dexName != ""
	for idx, coin := range dm.meta.Universe {
		assetID := uint32(idx)
		if isHIP3 {
			assetID = hip3AssetID(dm.dexIdx, idx)
		}
		native := stripDexPrefix(coin.Name, dm.dexName)
		id := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: native}
		wireCoin := coin.Name
		if isHIP3 && !strings.Contains(wireCoin, ":") {
			wireCoin = dm.dexName + ":" + native
		}
		c.metaByCoin[wireCoin] = id
		if !c.allowCoinForDex(id, dm.dexName) {
			continue
		}
		c.metaByID[id] = assetMetaEntry{AssetID: assetID, Coin: wireCoin, Dex: dm.dexName, SzDecimals: coin.SzDecimals, IsHIP3: isHIP3}
		if _, exists := c.metaByCoin[native]; !exists {
			c.metaByCoin[native] = id
		}
	}
}

func (c *Client) buildVenueMetaSnapshot(dexList []parsedDexMeta, ids []spec.InstrumentID) (execution.VenueMetaSnapshot, error) {
	filter := makeIDFilter(ids)
	snap := execution.VenueMetaSnapshot{
		Listings: make(map[spec.InstrumentID]spec.ListingSpec),
		Tradable: make(map[spec.InstrumentID]bool),
	}
	for _, dm := range dexList {
		if err := c.appendDexMeta(&snap, dm, filter); err != nil {
			return execution.VenueMetaSnapshot{}, err
		}
	}
	return snap, nil
}

func (c *Client) appendDexMeta(snap *execution.VenueMetaSnapshot, dm parsedDexMeta, filter map[spec.InstrumentID]bool) error {
	nowUs := c.nowUs()
	for _, coin := range dm.meta.Universe {
		id := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: stripDexPrefix(coin.Name, dm.dexName)}
		if !c.shouldIncludeCoin(id, dm.dexName, filter) {
			continue
		}
		listing, err := c.convertCoinToListing(id, coin, dm, nowUs)
		if err != nil {
			return err
		}
		snap.Listings[id] = listing
		snap.Tradable[id] = !coin.IsDelisted
	}
	return nil
}

func (c *Client) allowCoinForDex(id spec.InstrumentID, dexName string) bool {
	if pinned := c.cfg.DexByInstrument[id]; pinned != "" {
		return dexName == pinned
	}
	return true
}

func (c *Client) shouldIncludeCoin(id spec.InstrumentID, dexName string, filter map[spec.InstrumentID]bool) bool {
	if len(filter) > 0 && !filter[id] {
		return false
	}
	return c.allowCoinForDex(id, dexName)
}

func (c *Client) convertCoinToListing(id spec.InstrumentID, coin wirePerpUniverseItem, dm parsedDexMeta, nowUs int64) (spec.ListingSpec, error) {
	var localTiers []spec.MarginTier
	if c.cfg.Registry != nil {
		if l, err := c.cfg.Registry.ListingAt(id, "", nowUs); err == nil {
			localTiers = l.MarginTiers
		}
	}
	tiers, err := buildRemoteMarginTiers(coin, dm.tables, localTiers)
	if err != nil {
		return spec.ListingSpec{}, err
	}
	lotStep, err := pow10Int128(-coin.SzDecimals)
	if err != nil {
		return spec.ListingSpec{}, err
	}
	mode := spec.MarginCross
	if coin.OnlyIsolated || dm.dexName != "" {
		mode = spec.MarginIsolated
	}
	return spec.ListingSpec{
		InstrumentID: id, QuoteAsset: spec.AssetUSDC, MarginAsset: spec.AssetUSDC,
		MarginMode: mode, LotStep: lotStep, TickTable: BuildTickTable(coin.SzDecimals, false),
		MarginTiers: tiers,
	}, nil
}
