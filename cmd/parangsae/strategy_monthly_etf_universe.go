package main

import (
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/KimSeogyu/parangsae/internal/instrument"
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

func (u pinnedETFUniverse) requireMember(symbol string, market instrument.Market) error {
	if !u.contains(symbol) {
		return fmt.Errorf("%w: %s is not in %s", errETFUniverseMismatch, symbol, u.name)
	}
	if market != instrument.MarketKRXETF {
		return fmt.Errorf("%w: %s of %s must trade as KRX_ETF, got market %d", errETFUniverseMismatch, symbol, u.name, market)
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
