package court

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestOnlyARunErrorLeavesTheHoldoutUnevaluated(t *testing.T) {
	stopped := errors.New("run stopped")
	cutoff := func(out cutoffOutcome) holdoutPrecheck {
		return firstCausalityFailure([]cutoffOutcome{out})
	}
	delay := func(out stressOutcome) holdoutPrecheck {
		_, fail := checkAlphaStressOutcome("+1 bar entry delay", runtime.RunConfig{}, out, mustInt128(1))
		return fail
	}
	cost := func(out stressOutcome) holdoutPrecheck {
		_, fail := checkAlphaStressOutcome("2x friction stress", runtime.RunConfig{}, out, mustInt128(1))
		return fail
	}
	finished := stressOutcome{}
	for name, tc := range map[string]struct {
		fail    holdoutPrecheck
		errored bool
	}{
		"mutated run stopped":  {cutoff(cutoffOutcome{runErr: stopped}), true},
		"lookahead found":      {cutoff(cutoffOutcome{diff: "hash differs"}), false},
		"delay run stopped":    {delay(stressOutcome{err: stopped}), true},
		"delay run finished":   {delay(finished), false},
		"2x cost run stopped":  {cost(stressOutcome{err: stopped}), true},
		"2x cost run finished": {cost(finished), false},
	} {
		if tc.fail.summary == "" || errors.Is(tc.fail.runErr, stopped) != tc.errored {
			t.Errorf("%s: %q must count as a run error=%v, got %v", name, tc.fail.summary, tc.errored, tc.fail.runErr)
		}
	}
}

func TestAHoldoutRerunThatErroredIsNotRecordedAsALoss(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold.manifest.json", holdFacts, holdMeta)

	signer, kr := testKeyringAndSigner(t)

	for name := range map[string]bool{
		"holdout stress/p1 failure": true,
	} {
		t.Run(name, func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			var holdBaseDone atomic.Bool
			var sawHoldBase atomic.Bool
			req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
			req.HypothesisID = "H_RERUN"
			req.TrialLog = trialLog
			req.PreregPath = preregPathFor(trialLog)
			req.PreregSHA256 = ""
			req.UnlockHoldout = true
			req.HoldoutManifestPath = "hold.manifest.json"
			req.HoldoutStart = "2025-01-01"
			req.HoldoutEnd = "2025-12-31"
			req.ReceiptSigner = signer
			req.ReceiptKeyring = &kr
			req.StrategyFactory = func() runtime.Strategy {
				if holdBaseDone.Load() {
					return &failsInHoldoutStrat{failYear: 2025}
				}
				inner := &multiTradeStrat{}
				return &funcTestStrat{
					name: inner.CanonicalSpec(),
					onFact: func(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
						if ev.Value().TS.SourceAvailable >= 1735689600000000 {
							sawHoldBase.Store(true)
						}
						return inner.OnFact(ev, view)
					},
					fn: func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
						if sawHoldBase.Load() {
							holdBaseDone.Store(true)
						}
						return inner.OnDecision(availUs, view)
					},
				}
			}

			v, err := Judge(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if v.Status != StatusRefuted || !strings.Contains(v.Propositions[3].Summary, "holdout") {
				t.Fatalf("expected REFUTED holdout error, got:\n%s", FormatVerdict(v))
			}
			log, err := forward.ReadTrialLog(trialLog.path)
			if err != nil {
				t.Fatal(err)
			}
			if res, ok := log.ResultOf(1); !ok || res.VerdictStatus != "HOLDOUT_NOT_EVALUATED" {
				t.Fatalf("recorded holdout result %+v (found=%v), want HOLDOUT_NOT_EVALUATED", res, ok)
			}
		})
	}
}
