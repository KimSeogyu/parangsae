package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestW2ETFPreregistrationsStateTheFrozenParameters(t *testing.T) {
	for _, c := range w2etfCases() {
		slug := "2026-12-22-" + strings.ReplaceAll(c.key, "_", "-")
		raw, err := os.ReadFile(filepath.Join("..", "..", "research", "prereg", slug+".md"))
		if err != nil {
			t.Fatal(err)
		}
		doc := string(raw)
		for _, want := range append(c.streamSymbols(),
			fmt.Sprintf("%+v", w2etfStrategy(t, c.key)),
			"Hypothesis ID: `"+slug+"`",
			"--strategy "+c.key+" --market KRX_ETF",
			"--initial-krw 100000000 --idle-rate-bps 300 --max-participation-bps 1000",
			"Holdout: from 2025-01-01, sealed",
		) {
			if !strings.Contains(doc, want) {
				t.Fatalf("%s.md does not state %q", slug, want)
			}
		}
	}
}
