package main

import (
	"testing"
)

func TestWP6CourtExitCodeSeparatesDevPassFromRefuted(t *testing.T) {
	f := wp6NewCourtFixture(t)
	if rc := f.court("H_WP6_EXIT_DEVPASS"); rc != 3 {
		t.Fatalf("a dev-only run that passes P1..P3 with the holdout sealed must exit 3 (DEV_PASS), got %d", rc)
	}
	if rc := f.court("H_WP6_EXIT_REFUTED", "--idle-rate-bps=100000"); rc != 1 {
		t.Fatalf("a dev-only run that fails P3 must exit 1 (REFUTED), got %d", rc)
	}
}
