package court

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
)

func TestWP6HoldoutSealIsWindowGlobalAcrossStrategyNames(t *testing.T) {
	trialLog := canonicalTestLog(t)
	preregA := preregPathFor(trialLog)
	preregB := filepath.Join(filepath.Dir(preregA), "prereg_b.md")
	if err := os.WriteFile(preregB, []byte("# prereg B\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	holdFactsB, holdMetaB := buildSyntheticEdgeDataset(t, 2025, "holdout")
	const ninetyDaysUs = int64(90 * 24 * time.Hour / time.Microsecond)
	for i := range holdFactsB {
		holdFactsB[i].TS.SourceEvent += ninetyDaysUs
		holdFactsB[i].TS.SourceAvailable += ninetyDaysUs
		holdFactsB[i].TS.LocalReceived += ninetyDaysUs
	}
	holdMetaB.ManifestSHA256 = strings.Repeat("9", 64)
	holdMetaB.HoldoutStart = "2025-06-01"
	holdMetaB.HoldoutEnd = "2026-03-31"
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold.manifest.json", holdFacts, holdMeta)
	fac.addDataset("hold_b.manifest.json", holdFactsB, holdMetaB)

	signer, kr := testKeyringAndSigner(t)

	reqA := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	reqA.HypothesisID = "H_SEAL_A"
	reqA.StrategyID = "strat_a"
	reqA.TrialLog = trialLog
	reqA.PreregPath = preregA
	reqA.PreregSHA256 = ""
	reqA.UnlockHoldout = true
	reqA.HoldoutManifestPath = "hold.manifest.json"
	reqA.HoldoutStart = "2025-01-01"
	reqA.HoldoutEnd = "2025-12-31"
	reqA.ReceiptSigner = signer
	reqA.ReceiptKeyring = &kr
	reqA.TrialLogCheckpoint = zeroPrefixCheckpoint()
	reqA.StrategyFactory = func() runtime.Strategy {
		inner := &multiTradeStrat{}
		return &funcTestStrat{name: "strat_a", onFact: inner.OnFact, fn: inner.OnDecision}
	}

	first, err := Judge(context.Background(), reqA)
	if err != nil || first.Status != StatusProvenValid {
		t.Fatalf("first unlock must succeed with PROVEN_VALID, err=%v:\n%s", err, FormatVerdict(first))
	}

	reqB := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	reqB.HypothesisID = "H_SEAL_B"
	reqB.StrategyID = "strat_b"
	reqB.TrialLog = trialLog
	reqB.PreregPath = preregB
	reqB.PreregSHA256 = ""
	reqB.UnlockHoldout = true
	reqB.HoldoutManifestPath = "hold_b.manifest.json"
	reqB.HoldoutStart = "2025-06-01"
	reqB.HoldoutEnd = "2026-03-31"
	reqB.ReceiptSigner = signer
	reqB.ReceiptKeyring = &kr
	reqB.TrialLogCheckpoint = zeroPrefixCheckpoint()
	reqB.StrategyFactory = func() runtime.Strategy {
		inner := &multiTradeStrat{}
		return &funcTestStrat{name: "strat_b", onFact: inner.OnFact, fn: inner.OnDecision}
	}

	if _, err := Judge(context.Background(), reqB); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
		t.Fatalf("overlapping holdout unlock under a second strategy must fail with ErrHoldoutAlreadyUsed, got %v", err)
	}
}
