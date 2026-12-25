package main

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type pinnedETF struct {
	symbol      string
	firstListed int
}

type pinnedETFUniverse struct {
	name   string
	assets []pinnedETF
	cash   string
}

var multiAssetETFUniverse = pinnedETFUniverse{
	name: "multi_asset_12",
	assets: []pinnedETF{
		{symbol: "069500"},
		{symbol: "101280"},
		{symbol: "114260"},
		{symbol: "130680"},
		{symbol: "132030"},
		{symbol: "133690"},
		{symbol: "136340"},
		{symbol: "138230"},
		{symbol: "143850"},
		{symbol: "148070"},
		{symbol: "192090", firstListed: 20140217},
		{symbol: "195930", firstListed: 20140430},
	},
	cash: "153130",
}

var sectorETFUniverse = pinnedETFUniverse{
	name: "krx_sector_10",
	assets: []pinnedETF{
		{symbol: "091160"},
		{symbol: "091170"},
		{symbol: "091180"},
		{symbol: "102960"},
		{symbol: "102970"},
		{symbol: "117460"},
		{symbol: "117680"},
		{symbol: "117700"},
		{symbol: "140700"},
		{symbol: "140710"},
	},
	cash: "153130",
}

func monthIndex(d timeline.Date) int {
	return d.Year()*12 + int(d.Month()) - 1
}

func (e pinnedETF) listedBy(month int) bool {
	if e.firstListed == 0 {
		return true
	}
	first := timeline.MakeDate(e.firstListed/10000, time.Month(e.firstListed/100%100), e.firstListed%100)
	return monthIndex(first) <= month
}

func (u pinnedETFUniverse) symbols() []string {
	out := make([]string, 0, len(u.assets)+1)
	for _, a := range u.assets {
		out = append(out, a.symbol)
	}
	out = append(out, u.cash)
	sort.Strings(out)
	return out
}

func (u pinnedETFUniverse) contains(symbol string) bool {
	return symbol == u.cash || slices.ContainsFunc(u.assets, func(a pinnedETF) bool { return a.symbol == symbol })
}

func (u pinnedETFUniverse) requireMember(id spec.InstrumentID) error {
	if !u.contains(id.NativeSymbol) {
		return fmt.Errorf("%w: %s is not in %s", errETFUniverseMismatch, id.NativeSymbol, u.name)
	}
	if id.VenueID != spec.VenueIDKRX || id.MarketType != spec.MarketETF {
		return fmt.Errorf("%w: %s of %s must trade as KRX:etf, got %s", errETFUniverseMismatch, id.NativeSymbol, u.name, id.String())
	}
	return nil
}

func (u pinnedETFUniverse) requireSeen(seen map[string]bool, month int) error {
	for _, a := range append(slices.Clone(u.assets), pinnedETF{symbol: u.cash}) {
		if a.listedBy(month) && !seen[a.symbol] {
			return fmt.Errorf("%w: %s of %s has no bar by the end of %04d-%02d", errETFUniverseMismatch, a.symbol, u.name, month/12, month%12+1)
		}
	}
	return nil
}

func newETFEqualWeightStrat() runtime.Strategy {
	return newMonthlyETFStrat("kr_etf_equal_weight_v1", equalWeightRule{}, multiAssetETFUniverse)
}

func newETFRiskParityV2Strat() runtime.Strategy {
	return newMonthlyETFStrat("kr_etf_risk_parity_v2", inverseVolRule{volSessions: 60}, multiAssetETFUniverse)
}

func newETFTSMOM121Strat() runtime.Strategy {
	return newMonthlyETFStrat("kr_etf_tsmom_12_1_v1", momentumRule{window: returnWindow{months: 12, skip: 1}, slots: 12}, multiAssetETFUniverse)
}

func newETFTrend10MStrat() runtime.Strategy {
	return newMonthlyETFStrat("kr_etf_trend_10m_v1", movingAverageRule{months: 10}, multiAssetETFUniverse)
}

func newETFRelativeStrengthStrat() runtime.Strategy {
	return newMonthlyETFStrat("kr_etf_relative_strength_v1", momentumRule{window: returnWindow{months: 12, skip: 1}, slots: 3}, multiAssetETFUniverse)
}

func newETFSectorMom121Strat() runtime.Strategy {
	return newMonthlyETFStrat("kr_etf_sector_mom_12_1_v1", momentumRule{window: returnWindow{months: 12, skip: 1}, slots: 3}, sectorETFUniverse)
}

func newETFSectorLowvolStrat() runtime.Strategy {
	return newMonthlyETFStrat("kr_etf_sector_lowvol_v1", lowVolRule{volSessions: 252, slots: 3}, sectorETFUniverse)
}

func newETFSectorReversal1MStrat() runtime.Strategy {
	return newMonthlyETFStrat("kr_etf_sector_reversal_1m_v1", reversalRule{window: returnWindow{months: 1}, slots: 3}, sectorETFUniverse)
}
