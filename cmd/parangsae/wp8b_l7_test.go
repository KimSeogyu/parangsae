package main

import (
	"testing"
)

func TestWP8bL7AdapterRestartEverySessionKeepsCourtParity(t *testing.T) {
	for _, tc := range wp8bParityCases() {
		t.Run(tc.key, func(t *testing.T) {
			stats := wp8bAssertAdapterCourtParity(t, tc, 5, true)
			if tc.key == "etf_cta" && !stats.stopped {
				t.Fatalf("etf_cta scenario never persisted a trailing-stop peak across a restart")
			}
		})
	}
}

func TestWP8bL7AdapterFirstStartWarmsUpInsteadOfGoingSilent(t *testing.T) {
	for _, tc := range wp8bParityCases() {
		if tc.key == "etf_cta" {
			continue
		}
		t.Run(tc.key, func(t *testing.T) {
			wp8bAssertAdapterCourtParity(t, tc, 45, true)
		})
	}
}
