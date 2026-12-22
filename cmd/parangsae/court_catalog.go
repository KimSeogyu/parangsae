package main

import "strings"

type courtStrategyEntry struct {
	key              string
	onHold           bool
	ranksWholeStream bool
}

var courtStrategyCatalog = []courtStrategyEntry{
	{key: "tender"},
	{key: "rights"},
	{key: "etf_cta"},
	{key: "etf_risk_parity"},
	{key: "regime_switch"},
	{key: "residual_mom", ranksWholeStream: true},
	{key: "buyback_cliff"},
	{key: "dividend_carry"},
	{key: "cb_refix"},
	{key: "flow_smart_money", onHold: true, ranksWholeStream: true},
	{key: "nxt_post_disclosure", onHold: true},
	{key: "long_short_pair", onHold: true, ranksWholeStream: true},
}

func ranksWholeStream(key string) bool {
	for _, e := range courtStrategyCatalog {
		if e.key == key {
			return e.ranksWholeStream
		}
	}
	return false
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
