package court

import (
	"errors"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
)

func TestWP6DevOnlyVerdictSeparatesDevPassFromDSRRefutation(t *testing.T) {
	cfg := defaultCourtTestConfig()
	judge := func(m int, trialLog TrialLog) Verdict {
		v, err := Judge(TrialRequest{
			HypothesisID:      "H_WP6_DEVPASS",
			PreregSHA256:      strings.Repeat("a", 64),
			CumulativeTrialsM: m,
			TrialLog:          trialLog,
			Stream:            buildSyntheticEdgeStream(2024),
			StrategyFactory:   func() engine.Strategy { return &multiTradeStrat{} },
			Config:            cfg,
		})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	pass := judge(1, canonicalTestLog(t))
	if string(pass.Status) != "DEV_PASS" || pass.Holdout != nil {
		t.Fatalf("P1..P3 + dev P4 gates passed with the holdout sealed must be DEV_PASS:\n%s", FormatVerdict(pass))
	}
	if pass.Propositions[3].Passed || pass.Propositions[3].Counterexample != "" {
		t.Fatalf("a sealed holdout is not evaluated: P4 must stay unpassed with no counterexample, got %+v", pass.Propositions[3])
	}
	dsrFail := judge(1_000_000, TrialLog{})
	if dsrFail.Status != StatusRefuted || dsrFail.Propositions[3].Counterexample == "" {
		t.Fatalf("a DSR failure at M must stay REFUTED with a P4 counterexample:\n%s", FormatVerdict(dsrFail))
	}
	if !dsrFail.Propositions[0].Passed || !dsrFail.Propositions[1].Passed || !dsrFail.Propositions[2].Passed || dsrFail.Appendix.DSR >= MinDeflatedSharpeProb {
		t.Fatalf("DEV_PASS requires DSR >= %.2f on top of P1..P3: this run must pass P1..P3 and fail only DSR:\n%s", MinDeflatedSharpeProb, FormatVerdict(dsrFail))
	}
	raw, err := MarshalVerdictJSON(pass)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := execution.VerifyProvenReceiptBytes(raw, "multi_trade_event"); !errors.Is(err, execution.ErrInvalidReceipt) {
		t.Fatalf("a DEV_PASS receipt must never satisfy the live PROVEN_VALID gate, got %v", err)
	}
	unlockFail, err := Judge(TrialRequest{
		HypothesisID:    "H_WP6_DEVPASS_UNLOCK",
		PreregSHA256:    strings.Repeat("b", 64),
		TrialLog:        canonicalTestLog(t),
		Stream:          buildSyntheticEdgeStream(2024),
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   buildSyntheticEdgeStream(2024),
	})
	if err != nil {
		t.Fatal(err)
	}
	if unlockFail.Status != StatusRefuted {
		t.Fatalf("an unlock request whose holdout precheck fails must be REFUTED, not DEV_PASS:\n%s", FormatVerdict(unlockFail))
	}
}
