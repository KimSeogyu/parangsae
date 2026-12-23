package main

import (
	"os"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/secrets"
)

func TestWP8aCmdTestsNeverReadDeveloperSecretsFile(t *testing.T) {
	t.Parallel()
	paths := secrets.DefaultPaths()
	if len(paths) != 1 || !strings.HasPrefix(paths[0], testIsolatedHome) {
		t.Fatalf("cmd tests must only search the isolated secrets file, got %v", paths)
	}
	if home, err := os.UserHomeDir(); err != nil || home != testIsolatedHome {
		t.Fatalf("cmd tests must run with an isolated HOME, got %q err=%v", home, err)
	}
}
