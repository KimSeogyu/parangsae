package hyperliquid

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type assetMetaEntry struct {
	AssetID    uint32
	Coin       string
	Dex        string
	SzDecimals int
	IsHIP3     bool
}

type wirePerpUniverseItem struct {
	Name          string `json:"name"`
	SzDecimals    int    `json:"szDecimals"`
	MaxLeverage   int64  `json:"maxLeverage"`
	OnlyIsolated  bool   `json:"onlyIsolated"`
	IsDelisted    bool   `json:"isDelisted"`
	MarginTableID int64  `json:"marginTableId"`
}

type wireMarginTier struct {
	LowerBound        string `json:"lowerBound"`
	MaxLeverage       int64  `json:"maxLeverage"`
	MaxNotional       string `json:"maxNotional"`
	IMDeduction       string `json:"imDeduction"`
	MaintenanceAmount string `json:"maintenanceAmount"`
}

type wireMarginTableBody struct {
	MarginTiers []wireMarginTier `json:"marginTiers"`
}

type wireAssetCtx struct {
	Funding  string `json:"funding"`
	OraclePx string `json:"oraclePx"`
	MarkPx   string `json:"markPx"`
	MidPx    string `json:"midPx"`
}

type wireMetaSection struct {
	Universe     []wirePerpUniverseItem `json:"universe"`
	MarginTables [][]json.RawMessage    `json:"marginTables"`
}

type parsedDexMeta struct {
	dexName string
	dexIdx  int
	meta    wireMetaSection
	ctxs    []wireAssetCtx
	tables  map[int64][]wireMarginTier
}

func parseHyperDecimal(raw string) (fixed.Int128, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fixed.Int128{}, nil
	}
	return fixed.ParseQuantize(s, fixed.Int128{}, fixed.RoundTrunc)
}

func decodeMetaAndAssetCtxs(body []byte) (parsedDexMeta, error) {
	var tuple []json.RawMessage
	if err := json.Unmarshal(body, &tuple); err != nil || len(tuple) < 2 {
		return parsedDexMeta{}, fmt.Errorf("%w: invalid metaAndAssetCtxs payload", ErrAPIRejected)
	}
	var meta wireMetaSection
	if err := json.Unmarshal(tuple[0], &meta); err != nil {
		return parsedDexMeta{}, err
	}
	var ctxs []wireAssetCtx
	if err := json.Unmarshal(tuple[1], &ctxs); err != nil {
		return parsedDexMeta{}, err
	}
	tables, err := parseMarginTables(meta.MarginTables)
	if err != nil {
		return parsedDexMeta{}, err
	}
	return parsedDexMeta{meta: meta, ctxs: ctxs, tables: tables}, nil
}

func parseMarginTables(raw [][]json.RawMessage) (map[int64][]wireMarginTier, error) {
	out := make(map[int64][]wireMarginTier, len(raw))
	for _, entry := range raw {
		if len(entry) < 2 {
			continue
		}
		var id int64
		if err := json.Unmarshal(entry[0], &id); err != nil {
			return nil, err
		}
		var body wireMarginTableBody
		if err := json.Unmarshal(entry[1], &body); err != nil {
			return nil, err
		}
		out[id] = body.MarginTiers
	}
	return out, nil
}

type wirePerpDex struct {
	Name string `json:"name"`
}

func decodePerpDexs(body []byte) (map[string]int, error) {
	var raw []json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}
	out := make(map[string]int)
	for idx, item := range raw {
		if strings.TrimSpace(string(item)) == "null" {
			continue
		}
		var d wirePerpDex
		if err := json.Unmarshal(item, &d); err != nil {
			return nil, err
		}
		if d.Name != "" && idx > 0 {
			out[d.Name] = idx
		}
	}
	return out, nil
}

func hip3AssetID(dexIdx, coinIdx int) uint32 {
	return uint32(100_000 + dexIdx*10_000 + coinIdx)
}

func stripDexPrefix(coin, dex string) string {
	if dex != "" && strings.HasPrefix(coin, dex+":") {
		return strings.TrimPrefix(coin, dex+":")
	}
	if idx := strings.IndexByte(coin, ':'); idx >= 0 {
		return coin[idx+1:]
	}
	return coin
}

func buildRemoteMarginTiers(coin wirePerpUniverseItem, tables map[int64][]wireMarginTier, localTiers []spec.MarginTier) ([]spec.MarginTier, error) {
	if coin.MarginTableID > 0 {
		if wt := tables[coin.MarginTableID]; len(wt) > 0 {
			return convertMarginTableTiers(wt, localTiers)
		}
	}
	if coin.MaxLeverage <= 0 {
		return nil, fmt.Errorf("%w: missing leverage for %s", ErrAPIRejected, coin.Name)
	}
	maxLev, err := fixed.Int128FromInt(coin.MaxLeverage)
	if err != nil {
		return nil, err
	}
	return []spec.MarginTier{{MaxLeverage: maxLev}}, nil
}

func convertMarginTableTiers(wt []wireMarginTier, localTiers []spec.MarginTier) ([]spec.MarginTier, error) {
	out := make([]spec.MarginTier, 0, len(wt))
	var prevIMDed, prevLB fixed.Int128
	var prevIMRBps int64
	for i, t := range wt {
		lb, err := parseHyperDecimal(t.LowerBound)
		if err != nil {
			return nil, err
		}
		maxLev, err := fixed.Int128FromInt(t.MaxLeverage)
		if err != nil || maxLev.Sign() <= 0 {
			return nil, fmt.Errorf("%w: invalid tier maxLeverage %d", ErrAPIRejected, t.MaxLeverage)
		}
		imrBps, mmrBps, err := deriveTierBps(maxLev)
		if err != nil {
			return nil, err
		}
		imDed, maintAmt, err := resolveTierDeductions(tierDedArgs{
			tier: t, idx: i, lb: lb, prevLB: prevLB, imrBps: imrBps, prevIMRBps: prevIMRBps, prevIMDed: prevIMDed,
		})
		if err != nil {
			return nil, err
		}
		maxNot, err := resolveTierMaxNotional(wt, i, lb, localTiers)
		if err != nil {
			return nil, err
		}
		out = append(out, spec.MarginTier{
			MaxNotional: maxNot, IMRBps: fixed.MustBps(imrBps), MMRBps: fixed.MustBps(mmrBps),
			IMDeduction: imDed, MaintenanceAmount: maintAmt, MaxLeverage: maxLev,
		})
		prevIMDed, prevLB, prevIMRBps = imDed, lb, imrBps
	}
	return out, nil
}

func deriveTierBps(maxLev fixed.Int128) (int64, int64, error) {
	imrRaw, err := fixed.Int128FromRaw(fixed.BpsDenom).MulDivCeil(fixed.ScaleInt128, maxLev)
	if err != nil {
		return 0, 0, err
	}
	imrBps, err := imrRaw.RawToInt64()
	if err != nil {
		return 0, 0, err
	}
	mmrRaw, err := imrRaw.MulDivCeil(fixed.Int128FromRaw(1), fixed.Int128FromRaw(2))
	if err != nil {
		return 0, 0, err
	}
	mmrBps, err := mmrRaw.RawToInt64()
	if err != nil {
		return 0, 0, err
	}
	return imrBps, mmrBps, nil
}

type tierDedArgs struct {
	tier       wireMarginTier
	idx        int
	lb         fixed.Int128
	prevLB     fixed.Int128
	imrBps     int64
	prevIMRBps int64
	prevIMDed  fixed.Int128
}

func resolveTierDeductions(a tierDedArgs) (fixed.Int128, fixed.Int128, error) {
	var imDed fixed.Int128
	if a.tier.IMDeduction != "" {
		var err error
		if imDed, err = parseHyperDecimal(a.tier.IMDeduction); err != nil {
			return fixed.Int128{}, fixed.Int128{}, err
		}
	} else if a.idx > 0 && a.lb.Cmp(a.prevLB) > 0 {
		diffBps := a.imrBps - a.prevIMRBps
		addDed, err := a.lb.MulDivFloor(fixed.Int128FromRaw(diffBps), fixed.Int128FromRaw(fixed.BpsDenom))
		if err != nil {
			return fixed.Int128{}, fixed.Int128{}, err
		}
		if imDed, err = a.prevIMDed.Add(addDed); err != nil {
			return fixed.Int128{}, fixed.Int128{}, err
		}
	}
	if a.tier.MaintenanceAmount != "" {
		maint, err := parseHyperDecimal(a.tier.MaintenanceAmount)
		return imDed, maint, err
	}
	maint, err := imDed.MulDivCeil(fixed.Int128FromRaw(1), fixed.Int128FromRaw(2))
	return imDed, maint, err
}

func resolveTierMaxNotional(wt []wireMarginTier, idx int, lb fixed.Int128, localTiers []spec.MarginTier) (fixed.Int128, error) {
	if wt[idx].MaxNotional != "" {
		return parseHyperDecimal(wt[idx].MaxNotional)
	}
	if idx+1 < len(wt) {
		return parseHyperDecimal(wt[idx+1].LowerBound)
	}
	if len(localTiers) == len(wt) && localTiers[idx].MaxNotional.Cmp(lb) > 0 {
		return localTiers[idx].MaxNotional, nil
	}
	return fixed.Int128FromInt(100_000_000)
}

func formatUintID(v uint64) string {
	return strconv.FormatUint(v, 10)
}
