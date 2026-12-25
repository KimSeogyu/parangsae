package court

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func seedHighVarianceTrialHistory(t *testing.T, trialLog TrialLog, count int) {
	t.Helper()
	realm := krxTestRealm()
	for i := 0; i < count; i++ {
		sr := "0.0"
		if i%2 == 1 {
			sr = "40.0"
		}
		_, err := forward.RecordTrialV2(trialLog.path, forward.TrialRecordV2{
			HypothesisID:        fmt.Sprintf("H_SEED_%d", i),
			StrategyID:          "seed_strat",
			CanonicalSpecSHA256: strings.Repeat("a", 64),
			PreregSHA256:        strings.Repeat("b", 64),
			DevManifestSHA256:   strings.Repeat("c", 64),
			AssetClass:          spec.AssetKRXEquity,
			InitialCapital:      map[spec.Realm]map[spec.AssetID]string{realm: {spec.AssetKRW: "5000000"}},
			ReportingCurrency:   spec.AssetKRW,
			BarInterval:         "1d",
			EvalReturnInterval:  spec.ReturnInterval1D,
			LiquidityPolicy:     spec.LiquidityVolumeCap,
			MaxParticipationBps: fixed.MustBps(1000),
			UniverseSpecSHA256:  strings.Repeat("e", 64),
			CourtCodeVersion:    forward.CourtCodeVersion,
			StrategyCodeSHA256:  strings.Repeat("a", 64),
			AssetSpecCodeSHA256: strings.Repeat("d", 64),
			PeriodsPerYear:      "250",
			DevSRAnnual:         sr,
			Status:              "DEV_PASS",
			Date:                "2026-12-22",
		}, true)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestWP6DevOnlyVerdictSeparatesDevPassFromDSRRefutation(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold.manifest.json", holdFacts, holdMeta)

	signer, kr := testKeyringAndSigner(t)
	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.HypothesisID = "H_WP6_DEVPASS"
	req.TrialLog = canonicalTestLog(t)
	req.PreregPath = preregPathFor(req.TrialLog)
	req.PreregSHA256 = ""
	req.ReceiptSigner = signer
	req.ReceiptKeyring = &kr
	req.TrialLogCheckpoint = zeroPrefixCheckpoint()
	req.StrategyFactory = func() runtime.Strategy { return &multiTradeStrat{} }

	pass, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if pass.Status != StatusDevPass || pass.HoldoutMetrics != nil {
		t.Fatalf("P1..P3 + dev P4 gates passed with holdout sealed must be DEV_PASS:\n%s", FormatVerdict(pass))
	}
	if pass.Propositions[3].Passed || pass.Propositions[3].Counterexample != "" {
		t.Fatalf("a sealed holdout is not evaluated: P4 must stay unpassed with no counterexample, got %+v", pass.Propositions[3])
	}

	rawPass, err := MarshalVerdictJSON(pass)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := expectedCodeVersionsFromReceipt(t, rawPass)
	if _, err := verifier.Verify(rawPass, expected, req.TrialLog.path); !errors.Is(err, forward.ErrInvalidReceipt) {
		t.Fatalf("a DEV_PASS receipt must never satisfy the PROVEN_VALID verifier gate, got %v", err)
	}

	highMLog := canonicalTestLog(t)
	seedHighVarianceTrialHistory(t, highMLog, 20)
	dsrReq := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	dsrReq.HypothesisID = "H_WP6_DSR_FAIL"
	dsrReq.TrialLog = highMLog
	dsrReq.PreregPath = preregPathFor(highMLog)
	dsrReq.PreregSHA256 = ""
	dsrReq.TrialLogCheckpoint = zeroPrefixCheckpoint()
	dsrReq.StrategyFactory = func() runtime.Strategy { return &multiTradeStrat{} }

	dsrFail, err := Judge(context.Background(), dsrReq)
	if err != nil {
		t.Fatal(err)
	}
	if dsrFail.Status != StatusRefuted || dsrFail.Propositions[3].Counterexample == "" {
		t.Fatalf("a DSR failure must stay REFUTED with a P4 counterexample:\n%s", FormatVerdict(dsrFail))
	}
	dsrVal, err := strconv.ParseFloat(dsrFail.Metrics.DSR, 64)
	if err != nil {
		t.Fatal(err)
	}
	if !dsrFail.Propositions[0].Passed || !dsrFail.Propositions[1].Passed || !dsrFail.Propositions[2].Passed || dsrVal >= MinDeflatedSharpeProb {
		t.Fatalf("DEV_PASS requires DSR >= %.2f on top of P1..P3: this run must pass P1..P3 and fail only DSR:\n%s", MinDeflatedSharpeProb, FormatVerdict(dsrFail))
	}

	unlockLog := canonicalTestLog(t)
	seedHighVarianceTrialHistory(t, unlockLog, 20)
	unlockReq := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	unlockReq.HypothesisID = "H_WP6_DEVPASS_UNLOCK"
	unlockReq.TrialLog = unlockLog
	unlockReq.PreregPath = preregPathFor(unlockReq.TrialLog)
	unlockReq.PreregSHA256 = ""
	unlockReq.UnlockHoldout = true
	unlockReq.HoldoutManifestPath = "hold.manifest.json"
	unlockReq.HoldoutStart = "2025-01-01"
	unlockReq.HoldoutEnd = "2025-12-31"
	unlockReq.ReceiptSigner = signer
	unlockReq.ReceiptKeyring = &kr
	unlockReq.TrialLogCheckpoint = zeroPrefixCheckpoint()
	unlockReq.StrategyFactory = func() runtime.Strategy { return &multiTradeStrat{} }
	unlockFail, err := Judge(context.Background(), unlockReq)
	if err != nil {
		t.Fatal(err)
	}
	if unlockFail.Status != StatusRefuted {
		t.Fatalf("an unlock request whose holdout precheck fails must be REFUTED, not DEV_PASS:\n%s", FormatVerdict(unlockFail))
	}
}
