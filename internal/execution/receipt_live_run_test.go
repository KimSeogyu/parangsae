package execution

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func liveRunReceipt(t *testing.T, edits ...string) VerifiedReceipt {
	t.Helper()
	const strat = "kr_etf_cta_v1"
	raw := bytes.Replace(validReceiptJSON(strat), []byte(`"cost_market"`), []byte(`"bar_symbols": "069500:KRX_ETF,114800:KRX_ETF",
      "cost_market"`), 1)
	for i := 0; i < len(edits); i += 2 {
		if !bytes.Contains(raw, []byte(edits[i])) {
			t.Fatalf("receipt fixture lacks %s", edits[i])
		}
		raw = bytes.Replace(raw, []byte(edits[i]), []byte(edits[i+1]), 1)
	}
	rec, err := VerifyProvenReceiptBytes(raw, strat)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func judgedLiveRun() LiveRun {
	return LiveRun{StrategyParams: "&{minDiscountBps:100}", BarSymbols: "069500:KRX_ETF,114800:KRX_ETF"}
}

func TestReceiptCoversOnlyTheRunItWasJudgedFor(t *testing.T) {
	if err := liveRunReceipt(t).VerifyLiveRun(judgedLiveRun()); err != nil {
		t.Errorf("judged universe: %v", err)
	}
	if err := liveRunReceipt(t, `"slippage_bps": 10`, `"slippage_bps": 25`).VerifyLiveRun(judgedLiveRun()); err != nil {
		t.Errorf("costs above the default schedule are conservative and must be accepted: %v", err)
	}
	for name, tc := range map[string]struct {
		edits []string
		field string
	}{
		"receipt written before the universe was recorded": {[]string{`"bar_symbols": "069500:KRX_ETF,114800:KRX_ETF",`, ""}, "bar_symbols"},
		"other universe":         {[]string{"069500:KRX_ETF,114800:KRX_ETF", "069500:KRX_ETF"}, "bar_symbols"},
		"judged as a stock":      {[]string{"114800:KRX_ETF", "114800:KRX_STOCK"}, "bar_symbols"},
		"other parameters":       {[]string{"minDiscountBps:100", "minDiscountBps:50"}, "strategy_params"},
		"idle rate above":        {[]string{`"idle_cash_rate_bps": 300`, `"idle_cash_rate_bps": 350`}, "idle_cash_rate_bps"},
		"idle rate below":        {[]string{`"idle_cash_rate_bps": 300`, `"idle_cash_rate_bps": 0`}, "idle_cash_rate_bps"},
		"US cost market":         {[]string{`"KRX_KOSPI"`, `"US"`}, "cost_market"},
		"unknown cost market":    {[]string{`"KRX_KOSPI"`, `"MARKET_9"`}, "cost_market"},
		"buy fee below default":  {[]string{`"buy_fee_bps": 2`, `"buy_fee_bps": 1`}, "buy_fee_bps"},
		"sell fee below default": {[]string{`"sell_fee_bps": 2`, `"sell_fee_bps": 1`}, "sell_fee_bps"},
		"slippage below default": {[]string{`"slippage_bps": 10`, `"slippage_bps": 9`}, "slippage_bps"},
		"own sell tax":           {[]string{`"has_sell_tax_override": false`, `"has_sell_tax_override": true`}, "has_sell_tax_override"},
	} {
		err := liveRunReceipt(t, tc.edits...).VerifyLiveRun(judgedLiveRun())
		if !errors.Is(err, ErrInvalidReceipt) || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s: want a refusal naming %s, got %v", name, tc.field, err)
		}
	}
	if err := (VerifiedReceipt{}).VerifyLiveRun(LiveRun{}); !errors.Is(err, ErrInvalidReceipt) {
		t.Errorf("an unverified receipt covers no run, got %v", err)
	}
}

func TestReceiptCoversAFilingStrategyOnlyWhenItWasJudgedOnStocks(t *testing.T) {
	filings := judgedLiveRun()
	filings.BarSymbols, filings.SelectsByFilings = "", true
	const recorded = `"bar_symbols": "069500:KRX_ETF,114800:KRX_ETF",`
	for name, tc := range map[string]struct {
		barSymbols string
		accepted   bool
	}{
		"one stock":              {`"bar_symbols": "001010:KRX_STOCK",`, true},
		"many stocks":            {`"bar_symbols": "001010:KRX_STOCK,001110:KRX_STOCK",`, true},
		"ETFs":                   {recorded, false},
		"an ETF after a stock":   {`"bar_symbols": "001010:KRX_STOCK,069500:KRX_ETF",`, false},
		"an ETF before a stock":  {`"bar_symbols": "001010:KRX_ETF,001110:KRX_STOCK",`, false},
		"a US stock":             {`"bar_symbols": "001010:KRX_STOCK,SPY:US",`, false},
		"no bar":                 {`"bar_symbols": "",`, false},
		"universe not recorded":  {"", false},
		"symbol without a kind":  {`"bar_symbols": "001010",`, false},
		"kind that only ends so": {`"bar_symbols": "001010:NOT_KRX_STOCK",`, false},
	} {
		err := liveRunReceipt(t, recorded, tc.barSymbols).VerifyLiveRun(filings)
		if tc.accepted && err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !tc.accepted && (!errors.Is(err, ErrInvalidReceipt) || !strings.Contains(err.Error(), "bar_symbols")) {
			t.Errorf("%s: want a refusal naming bar_symbols, got %v", name, err)
		}
	}
}
