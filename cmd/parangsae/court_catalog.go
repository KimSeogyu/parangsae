package main

import "strings"

type courtStrategyEntry struct {
	key              string
	onHold           bool
	ranksWholeStream bool
	selectsByFilings bool
}

var courtStrategyCatalog = []courtStrategyEntry{
	{key: "tender", selectsByFilings: true},
	{key: "rights", selectsByFilings: true},
	{key: "etf_cta"},
	{key: "etf_risk_parity"},
	{key: "regime_switch"},
	{key: "residual_mom", ranksWholeStream: true},
	{key: "buyback_cliff", selectsByFilings: true},
	{key: "dividend_carry", selectsByFilings: true},
	{key: "cb_refix", selectsByFilings: true},
	{key: "etf_equal_weight"},
	{key: "etf_risk_parity_v2"},
	{key: "etf_tsmom_12_1"},
	{key: "etf_trend_10m"},
	{key: "etf_relative_strength"},
	{key: "etf_sector_mom_12_1"},
	{key: "etf_sector_lowvol"},
	{key: "etf_sector_reversal_1m"},
	{key: "flow_smart_money", onHold: true, ranksWholeStream: true},
	{key: "nxt_post_disclosure", onHold: true, selectsByFilings: true},
	{key: "long_short_pair", onHold: true, ranksWholeStream: true},
}

func courtStrategyOf(key string) courtStrategyEntry {
	for _, e := range courtStrategyCatalog {
		if e.key == key {
			return e
		}
	}
	return courtStrategyEntry{key: key}
}

func courtStrategyUsage() string {
	names := make([]string, len(courtStrategyCatalog))
	for i, e := range courtStrategyCatalog {
		names[i] = e.key
		if e.onHold {
			names[i] += " (on hold)"
		}
	}
	return "strategy: " + strings.Join(names, " | ")
}
