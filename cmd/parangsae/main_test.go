package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"parangsae/internal/secrets"
)

func TestRunDispatchRejectsUnknownSubcommand(t *testing.T) {
	if rc := run(nil); rc != 2 {
		t.Fatalf("empty args: got %d want 2", rc)
	}
	if rc := run([]string{"unknown"}); rc != 2 {
		t.Fatalf("unknown cmd: got %d want 2", rc)
	}
	if rc := run([]string{"help"}); rc != 0 {
		t.Fatalf("help cmd: got %d want 0", rc)
	}
}

func TestRunLiveRejectsModeLiveFailClosed(t *testing.T) {
	rc := run([]string{
		"live",
		"--mode=live",
		"--confirm-live",
		"--max-order-krw=5000000",
		"--max-daily-loss-krw=500000",
		"--allow-unverified",
	})
	if rc != 2 {
		t.Fatalf("expected ModeLive to fail closed with exit code 2, got %d", rc)
	}
}

func TestBuildCredReportRedactsSecretsAndWarnsOnWideMode(t *testing.T) {
	dir := t.TempDir()
	widePath := filepath.Join(dir, "wide.env")
	strictPath := filepath.Join(dir, "secrets.env")
	if err := os.WriteFile(widePath, []byte("KIS_LIVE_APP_KEY=wide-ignored-secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(widePath, 0o644); err != nil {
		t.Fatal(err)
	}
	content := strings.Join([]string{
		"DART_API_KEY=dart-super-secret",
		"KIS_PAPER_APP_KEY=kis-paper-secret",
	}, "\n")
	if err := os.WriteFile(strictPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(strictPath, 0o600); err != nil {
		t.Fatal(err)
	}
	store := secrets.LoadFrom([]string{widePath, strictPath}, func(string) string { return "" })
	report := buildCredReport(store)

	if len(report.LoadedFiles) != 1 || report.LoadedFiles[0] != strictPath {
		t.Fatalf("unexpected LoadedFiles: %v", report.LoadedFiles)
	}
	if len(report.PermissionWarnings) != 1 || !strings.Contains(report.PermissionWarnings[0], "0644") {
		t.Fatalf("unexpected PermissionWarnings: %v", report.PermissionWarnings)
	}
	if len(report.OpenDART) != 1 || !report.OpenDART[0].Present || report.OpenDART[0].MatchedName != "DART_API_KEY" {
		t.Fatalf("unexpected OpenDART status: %+v", report.OpenDART)
	}
	if len(report.KISPaper) != 3 || !report.KISPaper[0].Present || report.KISPaper[1].Present || report.KISPaper[2].Present {
		t.Fatalf("unexpected KISPaper status: %+v", report.KISPaper)
	}
	if len(report.KISLive) != 3 || report.KISLive[0].Present || report.KISLive[1].Present || report.KISLive[2].Present {
		t.Fatalf("unexpected KISLive status (0644 file must not load): %+v", report.KISLive)
	}

	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(raw)
	if strings.Contains(encoded, "dart-super-secret") || strings.Contains(encoded, "kis-paper-secret") || strings.Contains(encoded, "wide-ignored-secret") {
		t.Fatalf("cred report leaked secret value: %s", encoded)
	}
}
