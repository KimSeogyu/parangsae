package court

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func w2LosingStream(t *testing.T, year int) *timeline.Stream {
	t.Helper()
	src := buildSyntheticEdgeStream(year)
	last, _ := src.LastAvailable()
	loss, err := fixed.PriceFromInt(9_000)
	if err != nil {
		t.Fatal(err)
	}
	var facts []timeline.Fact
	for _, cf := range src.CausalSlice(timeline.NewDecisionTime(last.Micros())) {
		f := cf.Value()
		if bar, ok := f.Payload.(pit.MarketBar); ok && bar.RawClose.Ticks() == 11_500*fixed.Scale {
			bar.RawOpen, bar.RawHigh, bar.RawLow, bar.RawClose, bar.PrevClose = loss, loss, loss, loss, loss
			f.Payload = bar
		}
		facts = append(facts, f)
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func w2JudgeOnLog(t *testing.T, trialLog TrialLog, hyp string, tweak func(*TrialRequest)) Verdict {
	t.Helper()
	req := TrialRequest{
		HypothesisID: hyp, PreregSHA256: strings.Repeat("c", 64), DataSHA256: strings.Repeat("d", 64),
		TrialLog: trialLog, Date: "2026-12-22",
		Stream: buildSyntheticEdgeStream(2024), StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config: defaultCourtTestConfig(),
	}
	tweak(&req)
	v, err := Judge(req)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func w2Unlock(hold *timeline.Stream) func(*TrialRequest) {
	return func(req *TrialRequest) {
		req.UnlockHoldout = true
		req.HoldoutStream = hold
	}
}

func w2WriteVerdict(t *testing.T, path string, v Verdict) string {
	t.Helper()
	raw, err := MarshalVerdictJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	return wp6WriteReceipt(t, filepath.Dir(path), filepath.Base(path), raw)
}

func TestW2ReceiptOfAFailedHoldoutCannotBeEditedToProven(t *testing.T) {
	dir := t.TempDir()
	trialLog := canonicalTestLog(t)
	v := w2JudgeOnLog(t, trialLog, "H_W2_FAILED", w2Unlock(w2LosingStream(t, 2025)))
	if v.Status != StatusRefuted || v.Holdout == nil || v.Holdout.NetExcessTicks >= 0 {
		t.Fatalf("setup: the holdout must be evaluated and lose:\n%s", FormatVerdict(v))
	}
	v.Status = StatusProvenValid
	v.Propositions[3].Passed = true
	v.Propositions[3].Counterexample = ""
	v.Holdout.NetExcessTicks = 1
	flipped := w2WriteVerdict(t, filepath.Join(dir, "flipped.json"), v)
	if _, err := VerifyProvenReceipt(flipped, trialLog.path, "multi_trade_event"); !errors.Is(err, ErrReceiptTrialLog) {
		t.Fatalf("a REFUTED holdout edited to PROVEN_VALID must contradict the trial log, got %v", err)
	}
}

func TestW2ProvenReceiptMustMatchItsRecordedVerdict(t *testing.T) {
	dir := t.TempDir()
	trialLog := canonicalTestLog(t)
	v := w2JudgeOnLog(t, trialLog, "H_W2_PROVEN", w2Unlock(buildSyntheticEdgeStream(2025)))
	if _, err := VerifyProvenReceipt(w2WriteVerdict(t, filepath.Join(dir, "good.json"), v), trialLog.path, "multi_trade_event"); err != nil {
		t.Fatalf("the genuine receipt must verify: %v", err)
	}
	for name, edit := range map[string]func(*Verdict){
		"holdout_excess": func(v *Verdict) { v.Holdout.NetExcessTicks++ },
		"dev_excess":     func(v *Verdict) { v.NetExcessTicks++ },
		"holdout_dsr":    func(v *Verdict) { v.Holdout.Appendix.DSR = 0.9999 },
		"p3_summary":     func(v *Verdict) { v.Propositions[2].Summary = "edited" },
	} {
		edited := v
		holdout := *v.Holdout
		edited.Holdout = &holdout
		edit(&edited)
		if _, err := VerifyProvenReceipt(w2WriteVerdict(t, filepath.Join(dir, name+".json"), edited), trialLog.path, "multi_trade_event"); !errors.Is(err, ErrReceiptTrialLog) {
			t.Errorf("a receipt with an edited %s must contradict the trial log, got %v", name, err)
		}
	}
}

func TestW2SideLogReceiptCannotBeEditedToCanonical(t *testing.T) {
	dir := t.TempDir()
	canonical := canonicalTestLog(t)
	genuine := w2JudgeOnLog(t, canonical, "H_W2_logPath", w2Unlock(buildSyntheticEdgeStream(2025)))
	raw, err := os.ReadFile(canonical.path)
	if err != nil {
		t.Fatal(err)
	}
	for name, sideLog := range map[string]string{
		"outside_any_repository":   filepath.Join(dir, "trials.jsonl"),
		"beside_the_canonical_log": filepath.Join(filepath.Dir(canonical.path), "side.jsonl"),
	} {
		if err := os.WriteFile(sideLog, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := VerifyProvenReceipt(w2WriteVerdict(t, filepath.Join(dir, name+".json"), genuine), sideLog, "multi_trade_event")
		if !errors.Is(err, ErrReceiptTrialLog) || !errors.Is(err, ErrTrialLogNotCanonical) {
			t.Errorf("%s: a receipt claiming canonical=true against a full copy of its log must be rejected, got %v", name, err)
		}
	}
	scratch := scratchTestLog(t, filepath.Join(dir, "scratch.jsonl"))
	edited := genuine
	edited.Provenance = w2JudgeOnLog(t, scratch, "H_W2_logPath", func(*TrialRequest) {}).Provenance
	edited.Provenance.TrialLog.Canonical = true
	edited.Provenance.HoldoutStreamSHA256 = genuine.Provenance.HoldoutStreamSHA256
	for _, logPath := range []string{scratch.path, canonical.path} {
		if _, err := VerifyProvenReceipt(w2WriteVerdict(t, filepath.Join(dir, "flag.json"), edited), logPath, "multi_trade_event"); !errors.Is(err, ErrReceiptTrialLog) {
			t.Errorf("a scratch anchor edited to canonical=true must contradict %s, got %v", logPath, err)
		}
	}
}

func TestW2ProvenReceiptWithoutARecordedResultIsRejected(t *testing.T) {
	dir := t.TempDir()
	trialLog := canonicalTestLog(t)
	v := w2JudgeOnLog(t, trialLog, "H_W2_CUT", w2Unlock(buildSyntheticEdgeStream(2025)))
	good := w2WriteVerdict(t, filepath.Join(dir, "good.json"), v)
	raw, err := os.ReadFile(trialLog.path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(raw, []byte("\n"))
	if err := os.WriteFile(trialLog.path, lines[0], 0o600); err != nil {
		t.Fatal(err)
	}
	rows, err := forward.ReadTrials(trialLog.path)
	if err != nil || len(rows) != 1 || !rows[0].HoldoutUnlocked {
		t.Fatalf("setup: only the unlock row must remain: rows=%+v err=%v", rows, err)
	}
	if _, err := VerifyProvenReceipt(good, trialLog.path, "multi_trade_event"); !errors.Is(err, ErrReceiptTrialLog) || !strings.Contains(err.Error(), "result") {
		t.Fatalf("an unlock without a recorded result (interrupted run or cut log) must reject the receipt, got %v", err)
	}
}

func TestW2HoldoutResultRowIsNotCountedAsATrial(t *testing.T) {
	trialLog := canonicalTestLog(t)
	dev := func(*TrialRequest) {}
	if v := w2JudgeOnLog(t, trialLog, "H_W2_M1", dev); v.CumulativeTrialsM != 1 {
		t.Fatalf("first dev trial M=%d, want 1", v.CumulativeTrialsM)
	}
	unlocked := w2JudgeOnLog(t, trialLog, "H_W2_M2", w2Unlock(buildSyntheticEdgeStream(2025)))
	next := w2JudgeOnLog(t, trialLog, "H_W2_M3", dev)
	if unlocked.CumulativeTrialsM != 2 || next.CumulativeTrialsM != 3 || next.Provenance.TrialLog.Seq != 3 {
		t.Fatalf("a holdout result row must not raise M: unlock M=%d next M=%d seq=%d", unlocked.CumulativeTrialsM, next.CumulativeTrialsM, next.Provenance.TrialLog.Seq)
	}
	raw, err := os.ReadFile(trialLog.path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n"))
	if len(lines) != 4 {
		t.Fatalf("the log must hold 3 trials and 1 holdout result, got %d lines", len(lines))
	}
	var result map[string]any
	if err := json.Unmarshal(lines[2], &result); err != nil {
		t.Fatal(err)
	}
	if result["result_of_seq"] != float64(2) || result["verdict_status"] != "PROVEN_VALID" {
		t.Fatalf("the line after the unlock must record its verdict, got %v", result)
	}
}
