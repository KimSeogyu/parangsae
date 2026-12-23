package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestWP6CourtStrategyParamsRenderDeterministically(t *testing.T) {
	t.Parallel()
	for _, key := range wp6ResolvableStrategyKeys(t) {
		factory, err := resolveStrategyFactory(key)
		if err != nil {
			t.Fatal(err)
		}
		a := fmt.Sprintf("%+v", factory())
		b := fmt.Sprintf("%+v", factory())
		if a != b || strings.Contains(a, "0x") {
			t.Fatalf("strategy %q fresh-instance params must render without addresses and identically across instances: %q vs %q", key, a, b)
		}
	}
}
