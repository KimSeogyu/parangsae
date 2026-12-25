package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestWP6CourtStrategyParamsRenderDeterministically(t *testing.T) {
	t.Parallel()
	for _, entry := range strategyRegistryEntries {
		desc, ok := lookupStrategyByCLIKey(entry.CLIKey)
		if !ok || desc.Factory == nil {
			t.Fatalf("strategy %q does not resolve", entry.CLIKey)
		}
		s1 := desc.Factory()
		s2 := desc.Factory()
		a := fmt.Sprintf("%+v", s1)
		b := fmt.Sprintf("%+v", s2)
		if a != b || strings.Contains(a, "0x") {
			t.Fatalf("strategy %q fresh-instance params must render without addresses and identically across instances: %q vs %q", entry.CLIKey, a, b)
		}
		c1 := s1.CanonicalSpec()
		c2 := s2.CanonicalSpec()
		if c1 == "" || c1 != c2 {
			t.Fatalf("strategy %q CanonicalSpec invalid or non-deterministic: %q vs %q", entry.CLIKey, c1, c2)
		}
	}
}
