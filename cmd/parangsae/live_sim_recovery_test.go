package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"parangsae/internal/broker/sim"
	"parangsae/internal/execution"
)

func (r *simRun) read(name string) []byte {
	r.t.Helper()
	raw, err := os.ReadFile(r.path(name))
	if err != nil {
		r.t.Fatal(err)
	}
	return raw
}

func (r *simRun) restore(name string, raw []byte) {
	r.t.Helper()
	if err := os.WriteFile(r.path(name), raw, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *simRun) keepAccountOrders(n int) {
	r.t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(r.read("account.json"), &doc); err != nil {
		r.t.Fatal(err)
	}
	var orders []json.RawMessage
	if err := json.Unmarshal(doc["orders"], &orders); err != nil {
		r.t.Fatal(err)
	}
	kept, err := json.Marshal(orders[:n])
	if err != nil {
		r.t.Fatal(err)
	}
	doc["orders"] = kept
	raw, err := json.Marshal(doc)
	if err != nil {
		r.t.Fatal(err)
	}
	r.restore("account.json", raw)
}

func (r *simRun) crashDuringFirstSubmit(persisted int) {
	r.t.Helper()
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
	ledgerBefore := r.read("ledger.json")
	r.mustAt(simDec23, 15, 21)
	lines := strings.SplitAfter(string(r.read("orders.wal.jsonl")), "\n")
	if !strings.Contains(lines[0], "\"kind\":\"VENUE\"") || !strings.Contains(lines[1], "\"kind\":\"PRE_SUBMIT\"") {
		r.t.Fatalf("unexpected WAL start: %s%s", lines[0], lines[1])
	}
	r.restore("orders.wal.jsonl", []byte(lines[0]+lines[1]))
	r.restore("ledger.json", ledgerBefore)
	r.keepAccountOrders(persisted)
}

func (r *simRun) ordersFor(symbol string) []simAccountOrder {
	r.t.Helper()
	var out []simAccountOrder
	for _, o := range r.account().Orders {
		if o.Symbol == symbol {
			out = append(out, o)
		}
	}
	return out
}

func TestSimCrashBetweenPersistingAndAcknowledgingAnOrderLosesAndRepeatsNothing(t *testing.T) {
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	r.crashDuringFirstSubmit(1)
	if rc, out := r.at(simDec23, 15, 23); rc != 1 || !strings.Contains(out, "unresolved Unknown order") {
		t.Fatalf("an order with an unknown outcome must stop the run until it is resolved: rc=%d\n%s", rc, out)
	}
	if rc, out := r.at(simDec23, 18, 1); rc != 1 || !strings.Contains(out, "pass --reset-halt") {
		t.Fatalf("after the fill the operator must confirm: rc=%d\n%s", rc, out)
	}
	r.mustAt(simDec23, 18, 2, "--reset-halt")
	first := r.ordersFor("069500")
	if len(first) != 1 || first[0].State != "Filled" {
		t.Fatalf("the persisted order must be filled exactly once, got %+v", first)
	}
	r.requireLedgerEqualsAccount()
	r.mustAt(simDec24, 15, 21)
	r.mustAt(simDec24, 18, 1)
	if again := r.ordersFor("069500"); len(again) != 1 {
		t.Fatalf("the filled order was sent again: %+v", again)
	}
	r.requireLedgerEqualsAccount()
	r.quotes.requireQuotesOnly(t)
}

func TestSimCrashBeforePersistingAnOrderSendsItAgainOnlyAfterTheOperatorReset(t *testing.T) {
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	r.crashDuringFirstSubmit(0)
	if rc, _ := r.at(simDec23, 15, 24); rc != 1 {
		t.Fatalf("rc=%d, want 1 while the order outcome is unknown", rc)
	}
	r.mustAt(simDec23, 15, 25, "--reset-halt")
	r.mustAt(simDec23, 18, 1)
	first := r.ordersFor("069500")
	if len(first) != 1 || first[0].State != "Filled" {
		t.Fatalf("the order must exist and fill exactly once, got %+v", first)
	}
	r.requireLedgerEqualsAccount()
}

func TestSimCrashAfterPersistingFillsBooksEachOfThemOnce(t *testing.T) {
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
	r.mustAt(simDec23, 15, 21)
	walBefore, ledgerBefore := r.read("orders.wal.jsonl"), r.read("ledger.json")
	r.mustAt(simDec23, 18, 1)
	accountAfter := string(r.read("account.json"))
	r.restore("orders.wal.jsonl", walBefore)
	r.restore("ledger.json", ledgerBefore)
	r.mustAt(simDec23, 18, 5)
	if got := string(r.read("account.json")); got != accountAfter {
		t.Fatal("restarting after the fills were persisted changed the simulated account")
	}
	r.requireFilledAtTheClose(simDec23, 9)
	r.requireLedgerEqualsAccount()
}

func TestSimDistributionOnAHeldETFStopsTheRunInsteadOfBecomingProfit(t *testing.T) {
	dual := simDualThroughJanuary("etf_equal_weight")
	exDate := -1
	for i, db := range dual["069500"] {
		if db.Bar.Date == simDec28 {
			exDate = i
		}
	}
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight", w2etfAdjustment{symbol: "069500", session: exDate, payout: 300}))
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
	r.mustAt(simDec23, 15, 21)
	r.mustAt(simDec23, 18, 1)
	r.mustAt(simDec24, 18, 1)
	r.mustAt(simDec28, 8, 0)
	before, ledgerBefore := string(r.read("account.json")), string(r.read("ledger.json"))
	for _, at := range [][2]int{{18, 1}, {23, 0}} {
		rc, out := r.at(simDec28, at[0], at[1])
		if rc != 1 || !strings.Contains(out, "a held symbol had a split or a distribution") || !strings.Contains(out, "069500 adjustment factor moved between 2026-12-24 and 2026-12-28") {
			t.Fatalf("run at %v after the ex-date: rc=%d\n%s", at, rc, out)
		}
	}
	if string(r.read("account.json")) != before || string(r.read("ledger.json")) != ledgerBefore {
		t.Fatal("a refused run changed the account or the ledger")
	}
}

type simScriptedHoldings struct {
	errs  []error
	calls int
}

func (h *simScriptedHoldings) VerifyHoldings(context.Context) error {
	err := h.errs[min(h.calls, len(h.errs)-1)]
	h.calls++
	return err
}

func TestSimRunningLoopStopsAtACorporateActionButRetriesAQuoteFailure(t *testing.T) {
	v, f := wp8bSetupLive(t, 10_000_000)
	c := newWP8bAdapterRunner(t, v, f, "etf_equal_weight", w2etfUniverseMembers(w2etfStrategyCase{"etf_equal_weight", w2etfMultiAsset}), w2etfDualFeed{}, "")
	outage := errors.New("quote outage")
	holdings := &simScriptedHoldings{errs: []error{outage, outage, sim.ErrCorporateAction}}
	c.runner.holdings = holdings
	s := &liveSession{opt: liveCLIOptions{pollInterval: time.Millisecond}, now: func() time.Time { return wp8bKST(simDec23, 11, 0, 0) }}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if rc := runLiveLoop(ctx, s, c.runner); rc != 1 || holdings.calls != 3 {
		t.Fatalf("rc=%d after %d checks, want exit 1 at the third", rc, holdings.calls)
	}
	if c.runner.state.adapter != nil {
		t.Fatal("a poll with unverified holdings must not decide")
	}
}

func TestSimAccountIsOwnedByOneProcess(t *testing.T) {
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
	other, err := sim.Open(sim.Config{Path: r.path("account.json"), Now: time.Now, Logger: wp8bDiscardLogger()})
	if err != nil {
		t.Fatal(err)
	}
	if rc, out := r.at(simDec22, 18, 2); rc != 1 || !strings.Contains(out, "held by another process") {
		t.Fatalf("a second process must be refused: rc=%d\n%s", rc, out)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	r.mustAt(simDec22, 18, 3)
}

func TestSimMissingOrDamagedAccountIsAnErrorNotAFreshStart(t *testing.T) {
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
	r.mustAt(simDec23, 15, 21)
	good := r.read("account.json")
	if err := os.Remove(r.path("account.json")); err != nil {
		t.Fatal(err)
	}
	if rc, out := r.at(simDec23, 15, 22); rc != 1 || !strings.Contains(out, "does not exist") {
		t.Fatalf("missing account: rc=%d\n%s", rc, out)
	}
	if err := os.Rename(r.path("ledger.json"), r.path("ledger.kept")); err != nil {
		t.Fatal(err)
	}
	if rc, out := r.at(simDec23, 15, 22, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000"); rc != 1 || !strings.Contains(out, "already holds simulated orders") {
		t.Fatalf("a used WAL must not get a new account: rc=%d\n%s", rc, out)
	}
	if _, err := os.Stat(r.path("account.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused run created an account: %v", err)
	}
	if err := os.Rename(r.path("ledger.kept"), r.path("ledger.json")); err != nil {
		t.Fatal(err)
	}
	r.restore("account.json", good[:len(good)-40])
	if rc, out := r.at(simDec23, 15, 22); rc != 1 || !strings.Contains(out, "simulated account file is corrupt") {
		t.Fatalf("damaged account: rc=%d\n%s", rc, out)
	}
}

func TestSimBootstrapCanBeRepeatedFromAnAccountThatWasAlreadyCreated(t *testing.T) {
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
	if err := os.Remove(r.path("ledger.json")); err != nil {
		t.Fatal(err)
	}
	if rc, out := r.at(simDec22, 18, 2, "--bootstrap-from-broker", "--sim-initial-cash-krw=20000000"); rc != 2 || !strings.Contains(out, "drop --sim-initial-cash-krw") {
		t.Fatalf("new cash for an existing account: rc=%d\n%s", rc, out)
	}
	r.mustAt(simDec22, 18, 2, "--bootstrap-from-broker")
	if cash := r.account().CashTicks; cash != 10_000_000*100_000_000 {
		t.Fatalf("cash changed to %d", cash)
	}
}

func TestSimAndKISStateCannotBeMixed(t *testing.T) {
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	r.mustAt(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000")
	setMockLiveCreds(t)
	v := newWP8bVenue(t, 10_000_000)
	v.positions = map[string]int64{}
	kisDir := t.TempDir()
	kisFiles := wp8bLiveFiles{dir: kisDir, wal: filepath.Join(kisDir, "wal.jsonl"), ledger: filepath.Join(kisDir, "ledger.json"), cache: filepath.Join(kisDir, "docs")}
	if rc, out := wp8bRunAt(t, wp8bKST(simDec22, 18, 1, 0), kisFiles.adapterArgs(v.srv.URL, "etf_equal_weight", r.universe, "--bootstrap-from-broker")); rc != 1 && rc != 0 {
		t.Fatalf("paper bootstrap rc=%d\n%s", rc, out)
	}
	if _, err := os.Stat(kisFiles.ledger); err != nil {
		t.Fatalf("the paper run must leave a ledger: %v", err)
	}
	w, err := execution.OpenWAL(kisFiles.wal)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Append(execution.WALRecord{Kind: "DAILY_LOSS", Date: "2026-12-22", LossTicks: 1}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	fresh := func() string { return filepath.Join(t.TempDir(), "new.jsonl") }
	live := []string{"--mode=live", "--confirm-live", "--max-order-krw=1000000", "--max-daily-loss-krw=1000000", "--allow-unverified"}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"sim ledger in paper":       {[]string{"--mode=paper", "--ledger-state=" + r.path("ledger.json"), "--wal=" + fresh()}, "belongs to another venue"},
		"sim wal in paper":          {[]string{"--mode=paper", "--ledger-state=" + kisFiles.ledger, "--wal=" + r.path("orders.wal.jsonl")}, "belongs to another venue"},
		"sim ledger in live":        {append([]string{"--ledger-state=" + r.path("ledger.json"), "--wal=" + fresh()}, live...), "belongs to another venue"},
		"sim wal in live":           {append([]string{"--ledger-state=" + kisFiles.ledger, "--wal=" + r.path("orders.wal.jsonl")}, live...), "belongs to another venue"},
		"paper ledger in sim":       {[]string{"--mode=sim", "--sim-account=" + r.path("account.json"), "--ledger-state=" + kisFiles.ledger, "--wal=" + r.path("orders.wal.jsonl")}, "belongs to another venue"},
		"paper wal in sim":          {[]string{"--mode=sim", "--sim-account=" + r.path("account.json"), "--ledger-state=" + r.path("ledger.json"), "--wal=" + kisFiles.wal}, "belongs to another venue"},
		"paper ledger as account":   {[]string{"--mode=sim", "--sim-account=" + kisFiles.ledger, "--ledger-state=" + r.path("ledger.json"), "--wal=" + r.path("orders.wal.jsonl")}, "not a simulated account"},
		"sim ledger as sim account": {[]string{"--mode=sim", "--sim-account=" + r.path("ledger.json"), "--ledger-state=" + r.path("missing.json"), "--wal=" + r.path("orders.wal.jsonl"), "--bootstrap-from-broker"}, "not a simulated account"},
	} {
		watched := []string{r.path("account.json"), r.path("ledger.json"), r.path("orders.wal.jsonl"), kisFiles.ledger, kisFiles.wal}
		var before []string
		for _, p := range watched {
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			before = append(before, string(raw))
		}
		args := append([]string{"live", "--strategy=etf_equal_weight", "--universe=" + wp8bUniverseFlag(r.universe), "--cache-dir=" + filepath.Join(kisDir, "docs"), "--kis-base-url=" + v.srv.URL, "--once"}, tc.args...)
		if rc, out := wp8bRunAt(t, wp8bKST(simDec22, 18, 5, 0), args); rc != 2 || !strings.Contains(out, tc.want) {
			t.Fatalf("%s: rc=%d, want exit 2 naming %q\n%s", name, rc, tc.want, out)
		}
		for i, p := range watched {
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != before[i] {
				t.Fatalf("%s: the refused run changed %s", name, p)
			}
		}
	}
	if n := v.orderPostCount(); n != 0 {
		t.Fatalf("%d orders were posted", n)
	}
}

func TestSimFlagsAreRefusedWhereTheyDoNotApply(t *testing.T) {
	r := newSimRun(t, "etf_equal_weight", nil)
	sameAsWAL := "--sim-account=" + r.path("orders.wal.jsonl")
	lockAsLedger := "--ledger-state=" + r.path("account.json.lock")
	for name, extra := range map[string][]string{
		"confirm-live":                {"--confirm-live"},
		"proven receipt":              {"--proven-receipt=" + r.path("receipt.json"), "--trial-log=" + r.path("trials.jsonl")},
		"cash without bootstrap":      {"--sim-initial-cash-krw=1000000"},
		"bootstrap without cash":      {"--bootstrap-from-broker"},
		"zero cash":                   {"--bootstrap-from-broker", "--sim-initial-cash-krw=0"},
		"negative cash":               {"--bootstrap-from-broker", "--sim-initial-cash-krw=-5"},
		"empty account path":          {"--sim-account="},
		"account is the wal":          {sameAsWAL},
		"account lock is the ledger":  {lockAsLedger},
		"sim account with paper":      {"--mode=paper"},
		"sim initial cash with paper": {"--mode=paper", "--sim-initial-cash-krw=1000000"},
		"sim account with live":       {"--mode=live", "--confirm-live", "--max-order-krw=1", "--max-daily-loss-krw=1", "--allow-unverified"},
	} {
		if rc, out := r.at(simDec22, 18, 1, extra...); rc != 2 {
			t.Fatalf("%s: rc=%d, want 2\n%s", name, rc, out)
		}
	}
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 || len(r.quotes.requests) != 0 {
		t.Fatalf("refused flags left %v and sent %v", entries, r.quotes.requests)
	}
}

func TestSimDefaultPathsDifferFromThePaperAndLiveDefaults(t *testing.T) {
	paper, err := parseLiveFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	simulated, err := parseLiveFlags([]string{"--mode=sim"})
	if err != nil {
		t.Fatal(err)
	}
	if simulated.walPath == paper.walPath || simulated.ledgerStatePath == paper.ledgerStatePath || simulated.cacheDir == paper.cacheDir {
		t.Fatalf("sim defaults collide with paper: %+v", simulated)
	}
	if err := validateSimOptions(simulated); err != nil {
		t.Fatalf("sim defaults must be usable: %v", err)
	}
	named, err := parseLiveFlags([]string{"--mode=sim", "--wal=a.jsonl", "--ledger-state=b.json", "--cache-dir=c"})
	if err != nil {
		t.Fatal(err)
	}
	if named.walPath != "a.jsonl" || named.ledgerStatePath != "b.json" || named.cacheDir != "c" {
		t.Fatalf("explicit paths were replaced: %+v", named)
	}
}

func TestSimNeedsTheLiveCredentialSetOnlyForQuotes(t *testing.T) {
	r := newSimRun(t, "etf_equal_weight", simDualThroughJanuary("etf_equal_weight"))
	t.Setenv("KIS_LIVE_APP_KEY", "")
	t.Setenv("KIS_LIVE_APP_SECRET", "")
	t.Setenv("KIS_LIVE_ACCOUNT_NO", "")
	if rc, out := r.at(simDec22, 18, 1, "--bootstrap-from-broker", "--sim-initial-cash-krw=10000000"); rc != 1 || !strings.Contains(out, "load kis config failed") {
		t.Fatalf("rc=%d\n%s", rc, out)
	}
}
