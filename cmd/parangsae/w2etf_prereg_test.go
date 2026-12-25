package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const w2etfTrialsBeforeTheFamily = 3

func TestW2ETFPreregistrationsStateTheFrozenParameters(t *testing.T) {
	t.Parallel()
	for _, c := range w2etfCases() {
		slug := "2026-12-22-" + strings.ReplaceAll(c.key, "_", "-")
		raw, err := os.ReadFile(filepath.Join("..", "..", "research", "prereg", slug+".md"))
		if err != nil {
			t.Fatal(err)
		}
		doc := string(raw)
		strat, ok := w2etfStrategy(t, c.key).(*monthlyETFStrat)
		if !ok {
			t.Fatalf("%s is not a monthlyETFStrat", c.key)
		}
		for _, want := range append(c.streamSymbols(),
			strat.name,
			strat.universe.name,
			"Hypothesis ID: `"+slug+"`",
			"--strategy "+c.key+" --market KRX_ETF",
			"--initial-krw 100000000 --idle-rate-bps 300 --max-participation-bps 1000",
			"Holdout: from 2025-01-01, sealed",
			fmt.Sprintf("--dev-report-out <dev report path> --family-trials %d\n", w2etfTrialsBeforeTheFamily+len(w2etfCases())),
			"`annual_volatility`",
			"`max_drawdown`",
			"and the dev report shows `family_dsr >= 0.95`",
		) {
			if !strings.Contains(doc, want) {
				t.Fatalf("%s.md does not state %q", slug, want)
			}
		}
	}
}
