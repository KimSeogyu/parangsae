package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

var testIsolatedHome string

func TestMain(m *testing.M) {
	liveSessionWindowsAt = wp8bLegacyTestsAssumeOpenMarket
	dir, err := os.MkdirTemp("", "parangsae-cmd-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	testIsolatedHome = dir
	if err := os.Setenv("HOME", dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := os.Setenv("PARANGSAE_SECRETS_FILE", filepath.Join(dir, "absent-secrets.env")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
