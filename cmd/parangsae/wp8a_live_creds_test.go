package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wp8aCaptureStdout(t *testing.T, fn func() int) (int, string) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	rc := fn()
	os.Stdout = old
	_ = f.Close()
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return rc, string(b)
}

func TestWP8aLiveBootstrapBalanceRejectionLogsModeTrIDAndCredentialNames(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setMockLiveCreds(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth2/tokenP":
			_, _ = w.Write([]byte(`{"access_token":"wp8a-cmd-token","expires_in":3600}`))
		case "/uapi/domestic-stock/v1/trading/inquire-balance":
			_, _ = w.Write([]byte(`{"rt_cd":"1","msg_cd":"90070000","msg1":"모의투자 처리계좌의 ID와 사용자정보가 상이하여 처리 불가능 합니다."}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	rc, out := wp8aCaptureStdout(t, func() int {
		return run([]string{
			"live", "--mode=paper", "--strategy=tender", "--once", "--bootstrap-from-broker",
			"--wal=" + filepath.Join(dir, "orders.wal.jsonl"),
			"--ledger-state=" + filepath.Join(dir, "ledger.json"),
			"--cache-dir=" + filepath.Join(dir, "docs"),
			"--kis-base-url=" + srv.URL,
			"--dart-base-url=" + srv.URL,
		})
	})
	if rc != 1 {
		t.Fatalf("expected bootstrap failure exit 1, got %d: %s", rc, out)
	}
	for _, want := range []string{"90070000", "mode=paper", "balance", "tr_id=VTTC8434R", "KIS_PAPER_APP_KEY", "KIS_PAPER_ACCOUNT_NO"} {
		if !strings.Contains(out, want) {
			t.Fatalf("bootstrap failure log must contain %q: %s", want, out)
		}
	}
	for _, secret := range []string{"test-kis-paper-key", "test-kis-paper-secret", "50123456", "wp8a-cmd-token"} {
		if strings.Contains(out, secret) {
			t.Fatalf("bootstrap failure log leaked %q: %s", secret, out)
		}
	}
}
