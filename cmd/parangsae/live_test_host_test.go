package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/secrets"
)

type liveTestHost struct {
	creds   map[string]string
	windows func(time.Time) liveSessionWindows
}

func mockLiveCreds() map[string]string {
	return map[string]string{
		"OPENDART_API_KEY":     "test-dart-live-key",
		"KIS_PAPER_APP_KEY":    "test-kis-paper-key",
		"KIS_PAPER_APP_SECRET": "test-kis-paper-secret",
		"KIS_PAPER_ACCOUNT_NO": "50123456-01",
		"KIS_LIVE_APP_KEY":     "test-kis-live-key",
		"KIS_LIVE_APP_SECRET":  "test-kis-live-secret",
		"KIS_LIVE_ACCOUNT_NO":  "60123456-01",
	}
}

func newLiveTestHost(windows func(time.Time) liveSessionWindows) *liveTestHost {
	return &liveTestHost{creds: mockLiveCreds(), windows: windows}
}

func (h *liveTestHost) currentWindows(now time.Time) liveSessionWindows { return h.windows(now) }

func (h *liveTestHost) run(t *testing.T, args []string) (int, string) {
	t.Helper()
	return h.runWithClock(t, time.Now, args)
}

func (h *liveTestHost) runAt(t *testing.T, at time.Time, args []string) (int, string) {
	t.Helper()
	return h.runWithClock(t, func() time.Time { return at }, args)
}

func (h *liveTestHost) runWithClock(t *testing.T, now func() time.Time, args []string) (int, string) {
	t.Helper()
	if len(args) == 0 || args[0] != "live" {
		t.Fatalf("liveTestHost drives the live subcommand, got %v", args)
	}
	var stdout bytes.Buffer
	rc := runLiveWithEnv(args[1:], liveEnv{
		loadSecrets: func() *secrets.Store {
			return secrets.LoadFrom(nil, func(name string) string { return h.creds[name] })
		},
		stdout: &stdout, now: now, windows: h.currentWindows,
	})
	return rc, stdout.String()
}
