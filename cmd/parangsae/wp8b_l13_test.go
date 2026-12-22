package main

import (
	"os"
	"strings"
	"testing"
)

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
	for _, tc := range []struct {
		first, second string
		bound         string
	}{
		{"tender", "rights", "kr_tender_exchange_v1"},
		{"rights", "tender", "kr_rights_exrights_v1"},
	} {
		t.Run(tc.first+"_then_"+tc.second, func(t *testing.T) {
			wp8bSetSessionWindows(t, wp8bClosedMarket)
			v, f := wp8bSetupLive(t, 50_000_000)
			if rc, out := wp8bRun(t, wp8bWithStrategy(f.args(v), tc.first)); rc != 0 {
				t.Fatalf("%s run rc=%d\n%s", tc.first, rc, out)
			}
			_, st, err := loadLiveSnapshot(f.ledger)
			if err != nil || st.strategy != tc.bound {
				t.Fatalf("a --once run must persist the strategy binding %q, got %q (err=%v)", tc.bound, st.strategy, err)
			}
			rc, out := wp8bRun(t, wp8bWithStrategy(f.args(v), tc.second))
			if rc != 2 || !strings.Contains(out, "belongs to live strategy "+tc.bound) {
				t.Fatalf("%s on a %s ledger-state must exit 2: rc=%d\n%s", tc.second, tc.first, rc, out)
			}
			if rc, out := wp8bRun(t, wp8bWithStrategy(f.args(v), tc.first)); rc != 0 {
				t.Fatalf("the bound strategy must still run: rc=%d\n%s", rc, out)
			}
			if got := v.orderPostCount(); got != 0 {
				t.Fatalf("binding checks sent %d order(s)", got)
			}
		})
	}
}

func TestWP8bL13BootstrapBindsTheLedgerStateToItsStrategy(t *testing.T) {
	wp8bSetSessionWindows(t, wp8bClosedMarket)
	v, f := wp8bSetupLive(t, 50_000_000)
	if err := os.Remove(f.ledger); err != nil {
		t.Fatal(err)
	}
	if rc, out := wp8bRun(t, wp8bWithStrategy(f.args(v, "--bootstrap-from-broker"), "rights")); rc != 0 {
		t.Fatalf("bootstrap run rc=%d\n%s", rc, out)
	}
	_, st, err := loadLiveSnapshot(f.ledger)
	if err != nil || st.strategy != "kr_rights_exrights_v1" {
		t.Fatalf("bootstrap must bind the new ledger-state to rights, got %q (err=%v)", st.strategy, err)
	}
	if rc, out := wp8bRun(t, f.args(v)); rc != 2 || !strings.Contains(out, "belongs to live strategy kr_rights_exrights_v1") {
		t.Fatalf("tender on a bootstrapped rights ledger-state must exit 2: rc=%d\n%s", rc, out)
	}
}
