package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func wp6ResolvableStrategyKeys(t *testing.T) []string {
	t.Helper()
	keys := make([]string, 0, len(strategyRegistryEntries))
	for _, entry := range strategyRegistryEntries {
		keys = append(keys, entry.CLIKey)
	}
	if len(keys) == 0 {
		t.Fatal("found no strategyRegistryEntries keys")
	}
	return keys
}

func wp6CourtUsage(t *testing.T) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	rc := run([]string{"court", "-h"})
	os.Stderr = orig
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if rc != 0 {
		t.Fatalf("court -h exit=%d, want 0", rc)
	}
	return string(out)
}

func TestWP6CourtHelpListsEveryStrategyWithOnHoldStatus(t *testing.T) {
	usage := wp6CourtUsage(t)
	onHold := map[string]bool{"long_short_pair": true, "nxt_post_disclosure": true, "flow_smart_money": true}
	for _, key := range wp6ResolvableStrategyKeys(t) {
		desc, ok := lookupStrategyByCLIKey(key)
		if !ok || desc.Factory == nil {
			t.Fatalf("key %q does not resolve via lookupStrategyByCLIKey", key)
		}
		if !strings.Contains(usage, key) {
			t.Fatalf("court help omits resolvable strategy %q:\n%s", key, usage)
		}
		marked := strings.Contains(usage, key+" (on hold)")
		if marked != onHold[key] {
			t.Fatalf("court help on-hold marker for %q = %v, want %v:\n%s", key, marked, onHold[key], usage)
		}
	}
	idx := strings.Index(usage, "strategy: ")
	if idx < 0 {
		t.Fatalf("court help lacks the strategy list:\n%s", usage)
	}
	line := usage[idx+len("strategy: "):]
	if end := strings.Index(line, " (default"); end >= 0 {
		line = line[:end]
	}
	if end := strings.IndexByte(line, '\n'); end >= 0 {
		line = line[:end]
	}
	for _, name := range strings.Split(line, " | ") {
		key := strings.TrimSuffix(strings.TrimSpace(name), " (on hold)")
		if desc, ok := lookupStrategyByCLIKey(key); !ok || desc.Factory == nil {
			t.Fatalf("court help lists %q which does not resolve", key)
		}
	}
}
