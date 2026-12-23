package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const simTestTornRecord = "{\"kind\":\"PRE_SUBMIT\",\"client_order_id\":\"abc"

type simKISSession struct {
	t     *testing.T
	r     *simRun
	venue *wp8bVenue
	files wp8bLiveFiles
	flags []string
}

func newSimKISSession(t *testing.T, r *simRun, mode string) *simKISSession {
	t.Helper()
	v := newWP8bVenue(t, 10_000_000)
	v.positions = map[string]int64{}
	dir := t.TempDir()
	s := &simKISSession{t: t, r: r, venue: v, files: wp8bLiveFiles{
		liveTestHost: newLiveTestHost(wp8bProductionSessionWindows),
		dir:          dir,
		wal:          filepath.Join(dir, "wal.jsonl"),
		ledger:       filepath.Join(dir, "ledger.json"),
		cache:        filepath.Join(dir, "docs"),
	}}
	if mode == "live" {
		s.flags = []string{"--mode=live", "--confirm-live", "--max-order-krw=1000000", "--max-daily-loss-krw=1000000", "--allow-unverified"}
	}
	if out := s.start("--bootstrap-from-broker"); !strings.Contains(out, "startup reconciliation passed") {
		t.Fatalf("%s bootstrap did not reconcile\n%s", mode, out)
	}
	return s
}

func (s *simKISSession) run(extra ...string) (int, string) {
	s.t.Helper()
	args := append(append([]string{}, s.flags...), extra...)
	return s.files.runAt(s.t, wp8bKST(simDec22, 18, 4, 0), s.files.adapterArgs(s.venue.srv.URL, s.r.strategy, s.r.universe, args...))
}

func (s *simKISSession) start(extra ...string) string {
	s.t.Helper()
	_, out := s.run(extra...)
	return out
}

func simReadFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func simTear(t *testing.T, path string) string {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(simTestTornRecord); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return simReadFile(t, path)
}

func TestSimRefusesTheWALOfAKISSessionThatHasNotOrderedYet(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"paper", "live"} {
		t.Run(mode, func(t *testing.T) {
			r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
			kis := newSimKISSession(t, r, mode)
			if before := simReadFile(t, kis.files.wal); before != "" {
				t.Fatalf("scenario needs a WAL without records, got %q", before)
			}
			rc, out := r.at(simDec22, 18, 3, "--wal="+kis.files.wal, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
			if rc != 2 || !strings.Contains(out, "belongs to another venue") {
				t.Fatalf("rc=%d, want exit 2 for the WAL of a %s session\n%s", rc, mode, out)
			}
			if after := simReadFile(t, kis.files.wal); after != "" {
				t.Fatalf("the refused run wrote %q", after)
			}
			if _, err := os.Stat(r.path("account.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the refused run created an account: %v", err)
			}
			if out := kis.start(); !strings.Contains(out, "startup reconciliation passed") {
				t.Fatalf("%s no longer starts on its own WAL\n%s", mode, out)
			}
		})
	}
}

func TestARefusedRunLeavesTheTornTailOfAnotherVenuesWAL(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"paper", "live"} {
		t.Run(mode, func(t *testing.T) {
			r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
			r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
			kis := newSimKISSession(t, r, mode)

			torn := simTear(t, kis.files.wal)
			if rc, out := r.at(simDec22, 18, 3, "--wal="+kis.files.wal); rc != 2 {
				t.Fatalf("sim on a %s WAL: rc=%d, want 2\n%s", mode, rc, out)
			}
			if after := simReadFile(t, kis.files.wal); after != torn {
				t.Fatalf("the refused sim run changed the %s WAL from %q to %q", mode, torn, after)
			}
			if rc, out := kis.run(); rc != 1 || !strings.Contains(out, "executor is halted") {
				t.Fatalf("%s must still halt on its own torn WAL: rc=%d\n%s", mode, rc, out)
			}

			torn = simTear(t, r.path("orders.wal.jsonl"))
			if rc, out := kis.run("--wal=" + r.path("orders.wal.jsonl")); rc != 2 {
				t.Fatalf("%s on a sim WAL: rc=%d, want 2\n%s", mode, rc, out)
			}
			if after := simReadFile(t, r.path("orders.wal.jsonl")); after != torn {
				t.Fatalf("the refused %s run changed the sim WAL from %q to %q", mode, torn, after)
			}
			if rc, out := r.at(simDec22, 18, 5); rc != 1 || !strings.Contains(out, "executor is halted") {
				t.Fatalf("sim must still halt on its own torn WAL: rc=%d\n%s", rc, out)
			}
			r.mustAt(simDec22, 18, 6, "--reset-halt")
		})
	}
}

func TestEverySpellingOfSimUsesTheSimRulesAndPaths(t *testing.T) {
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	r.quotes.now = wp8bKST(simDec22, 18, 1, 0)
	for _, mode := range []string{"sim", " Sim ", "S\u0130M"} {
		t.Run(mode, func(t *testing.T) {
			t.Chdir(t.TempDir())
			args := []string{
				"live", "--mode=" + mode, "--strategy=etf_equal_weight", "--universe=" + wp8bUniverseFlag(r.universe),
				"--kis-base-url=" + r.quotes.srv.URL, "--poll-timeout=2m", "--once", "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000",
			}
			if rc, out := r.runAt(t, r.quotes.now, append(args, "--confirm-live")); rc != 2 {
				t.Fatalf("--confirm-live must be refused: rc=%d\n%s", rc, out)
			}
			if entries, err := os.ReadDir("."); err != nil || len(entries) != 0 {
				t.Fatalf("a refused run left %v (%v)", entries, err)
			}
			if rc, out := r.runAt(t, r.quotes.now, args); rc != 0 {
				t.Fatalf("rc=%d\n%s", rc, out)
			}
			for _, path := range []string{simAccountDefault, simWALDefault, simLedgerStateDefault} {
				if _, err := os.Stat(path); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Stat("data/live"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a simulated run touched the paper and live directory: %v", err)
			}
		})
	}
}

func TestSimStartsWithoutAUsableAccountNumber(t *testing.T) {
	t.Parallel()
	for name, account := range map[string]string{"missing": "", "malformed": "bogus"} {
		t.Run(name, func(t *testing.T) {
			r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
			r.creds["KIS_LIVE_ACCOUNT_NO"] = account
			r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
		})
	}
}

func TestSimRefusesAQuoteServerURLWithAPath(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	for _, suffix := range []string{"/gw", "/uapi/domestic-stock/v1/trading", "/uapi/domestic-stock/v1/trading/order-cash", "/uapi/domestic-stock/v1/trading/order-cash%23", "/uapi/domestic-stock/v1/trading/order-cash?"} {
		rc, out := r.at(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000", "--kis-base-url="+r.quotes.srv.URL+suffix)
		if rc != 1 || len(r.quotes.requests) != 0 {
			t.Fatalf("%s: rc=%d and requests %v, want exit 1 and none\n%s", suffix, rc, r.quotes.requests, out)
		}
		if _, err := os.Stat(r.path("account.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: the refused run created an account: %v", suffix, err)
		}
	}
}

func TestSimLogsWhereItsQuotesComeFrom(t *testing.T) {
	t.Parallel()
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	for _, name := range []string{"KIS_LIVE_APP_KEY", "KIS_LIVE_APP_SECRET", "KIS_LIVE_ACCOUNT_NO"} {
		delete(r.creds, name)
	}
	r.creds["KIS_APP_KEY"] = "generic-key-value"
	r.creds["KIS_APP_SECRET"] = "generic-secret-value"
	out := r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
	for _, want := range []string{r.quotes.srv.URL, "KIS@env", "KIS_APP_KEY"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the start does not name %q\n%s", want, out)
		}
	}
	for _, secret := range []string{"generic-key-value", "generic-secret-value"} {
		if strings.Contains(out, secret) {
			t.Fatal("a credential value was logged")
		}
	}
}
