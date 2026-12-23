package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestWP8bL13LedgerStateStaysBoundToOneLiveStrategy(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 100_000_000)
	f.windows = wp8bProductionSessionWindows
	mon := timeline.MakeDate(2026, time.December, 21)
	cv := newWP8bChartVenue(t, v, wp8bSynthBars(wp8bTrendPaths(wp8bETFUniverse()), wp8bSessionsEndingAt(mon, 80)))
	noon := wp8bKST(timeline.MakeDate(2026, time.December, 22), 12, 0, 0)
	if rc, out := f.runAt(t, noon, f.adapterArgs(cv.srv.URL, "etf_cta", wp8bETFUniverse())); rc != 0 {
		t.Fatalf("etf_cta decision run rc=%d\n%s", rc, out)
	}

	if rc, out := f.runAt(t, noon, f.adapterArgs(cv.srv.URL, "etf_risk_parity", wp8bETFUniverse())); rc != 2 || !strings.Contains(out, "belongs to live strategy kr_etf_cta_v1") {
		t.Fatalf("a second bar strategy on the same ledger-state must be refused: rc=%d\n%s", rc, out)
	}
	tenderArgs := []string{"live", "--mode=paper", "--strategy=tender", "--wal=" + f.wal, "--ledger-state=" + f.ledger, "--cache-dir=" + f.cache, "--kis-base-url=" + cv.srv.URL, "--dart-base-url=" + cv.srv.URL, "--once"}
	if rc, out := f.runAt(t, noon, tenderArgs); rc != 2 || !strings.Contains(out, "belongs to live strategy kr_etf_cta_v1") {
		t.Fatalf("a disclosure strategy on a bar strategy's ledger-state must be refused: rc=%d\n%s", rc, out)
	}

	v2, f2 := wp8bSetupLive(t, 100_000_000)
	f2.windows = wp8bProductionSessionWindows
	cv2 := newWP8bChartVenue(t, v2, wp8bSynthBars(wp8bTrendPaths(wp8bETFUniverse()), wp8bSessionsEndingAt(mon, 80)))
	cash, _ := fixed.CashFromInt(100_000_000)
	st := newLiveRuntimeState()
	st.targetExit["005930"] = timeline.MakeDate(2026, time.December, 30)
	st.pendingRcept["005930"] = "20261218000031"
	if err := saveLiveSnapshot(f2.ledger, ledger.New(cash, ledger.AccountingFIFO), st); err != nil {
		t.Fatal(err)
	}
	if rc, out := f2.runAt(t, noon, f2.adapterArgs(cv2.srv.URL, "etf_cta", wp8bETFUniverse())); rc != 2 || !strings.Contains(out, "holds disclosure-strategy state") {
		t.Fatalf("a bar strategy on a tender ledger-state must be refused: rc=%d\n%s", rc, out)
	}
	if v.orderPostCount()+v2.orderPostCount() != 0 {
		t.Fatalf("refused runs must not send orders")
	}
}

func wp8bWithStrategy(args []string, strategy string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.HasPrefix(a, "--strategy=") {
			a = "--strategy=" + strategy
		}
		out = append(out, a)
	}
	return out
}

func TestWP8bL13DisclosureLedgerStateIsBoundToItsFirstStrategy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		first, second string
		bound         string
	}{
		{"tender", "rights", "kr_tender_exchange_v1"},
		{"rights", "tender", "kr_rights_exrights_v1"},
	} {
		t.Run(tc.first+"_then_"+tc.second, func(t *testing.T) {
			v, f := wp8bSetupLive(t, 50_000_000)
			f.windows = wp8bClosedMarket
			if rc, out := f.run(t, wp8bWithStrategy(f.args(v), tc.first)); rc != 0 {
				t.Fatalf("%s run rc=%d\n%s", tc.first, rc, out)
			}
			_, st, err := loadLiveSnapshot(f.ledger)
			if err != nil || st.strategy != tc.bound {
				t.Fatalf("a --once run must persist the strategy binding %q, got %q (err=%v)", tc.bound, st.strategy, err)
			}
			rc, out := f.run(t, wp8bWithStrategy(f.args(v), tc.second))
			if rc != 2 || !strings.Contains(out, "belongs to live strategy "+tc.bound) {
				t.Fatalf("%s on a %s ledger-state must exit 2: rc=%d\n%s", tc.second, tc.first, rc, out)
			}
			if rc, out := f.run(t, wp8bWithStrategy(f.args(v), tc.first)); rc != 0 {
				t.Fatalf("the bound strategy must still run: rc=%d\n%s", rc, out)
			}
			if got := v.orderPostCount(); got != 0 {
				t.Fatalf("binding checks sent %d order(s)", got)
			}
		})
	}
}

func TestWP8bL13BootstrapBindsTheLedgerStateToItsStrategy(t *testing.T) {
	t.Parallel()
	v, f := wp8bSetupLive(t, 50_000_000)
	f.windows = wp8bClosedMarket
	if err := os.Remove(f.ledger); err != nil {
		t.Fatal(err)
	}
	if rc, out := f.run(t, wp8bWithStrategy(f.args(v, "--bootstrap-from-broker"), "rights")); rc != 0 {
		t.Fatalf("bootstrap run rc=%d\n%s", rc, out)
	}
	_, st, err := loadLiveSnapshot(f.ledger)
	if err != nil || st.strategy != "kr_rights_exrights_v1" {
		t.Fatalf("bootstrap must bind the new ledger-state to rights, got %q (err=%v)", st.strategy, err)
	}
	if rc, out := f.run(t, f.args(v)); rc != 2 || !strings.Contains(out, "belongs to live strategy kr_rights_exrights_v1") {
		t.Fatalf("tender on a bootstrapped rights ledger-state must exit 2: rc=%d\n%s", rc, out)
	}
}
