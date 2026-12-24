package forward

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCommittedTrialLogStillVerifiesAndTakesARowWithBarSymbols(t *testing.T) {
	raw, err := os.ReadFile("../../research/prereg/trials.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := ReadTrialLog(path)
	if err != nil || len(before.Trials) < 9 {
		t.Fatalf("the committed rows must keep their hash chain: trials=%d err=%v", len(before.Trials), err)
	}
	for _, row := range before.Trials[:9] {
		if row.Config == nil || row.Config.BarSymbols != "" {
			t.Fatalf("trial_seq=%d was written without bar symbols, got config %+v", row.TrialSeq, row.Config)
		}
	}
	seq, err := RecordTrial(path, TrialRecord{HypothesisID: "H_NEXT", Status: "DEV", Config: &TrialConfig{BarSymbols: CanonicalSymbols([]string{"114800:KRX_ETF", "069500:KRX_ETF", "114800:KRX_ETF"})}})
	if err != nil || seq != len(before.Trials)+1 {
		t.Fatalf("seq=%d err=%v", seq, err)
	}
	after, err := ReadTrialLog(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := after.Trials[seq-1].Config.BarSymbols; got != "069500:KRX_ETF,114800:KRX_ETF" {
		t.Fatalf("bar symbols %q, want them sorted and unique", got)
	}
}
