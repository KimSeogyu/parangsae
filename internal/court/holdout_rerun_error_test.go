package court

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/forward"
)

func unlockWithInstances(instances *int, failing int) func(*TrialRequest) {
	return func(req *TrialRequest) {
		w2Unlock(buildSyntheticEdgeStream(2025))(req)
		req.StrategyFactory = func() engine.Strategy {
			*instances++
			if *instances == failing {
				return &failsInHoldoutStrat{}
			}
			return &multiTradeStrat{}
		}
	}
}

func TestOnlyARunErrorLeavesTheHoldoutUnevaluated(t *testing.T) {
	stopped := errors.New("run stopped")
	cutoff := func(out cutoffOutcome) holdoutPrecheck {
		return firstCausalityFailure([]cutoffOutcome{out})
	}
	delay := func(out stressOutcome) holdoutPrecheck {
		_, fail := checkDelayStressOutcome(defaultCourtTestConfig(), out, terminalWindow{})
		return fail
	}
	cost := func(scaleErr error, out stressOutcome) holdoutPrecheck {
		_, fail := checkCostStressOutcome(defaultCourtTestConfig(), scaleErr, out, terminalWindow{})
		return fail
	}
	finished := stressOutcome{res: &engine.RunResult{}}
	for name, tc := range map[string]struct {
		fail    holdoutPrecheck
		errored bool
	}{
		"mutation not built":     {cutoff(cutoffOutcome{mutErr: stopped}), true},
		"mutated run stopped":    {cutoff(cutoffOutcome{runErr: stopped}), true},
		"lookahead found":        {cutoff(cutoffOutcome{diff: "equity differs"}), false},
		"delay run stopped":      {delay(stressOutcome{err: stopped}), true},
		"delay run finished":     {delay(finished), false},
		"2x cost run stopped":    {cost(nil, stressOutcome{err: stopped}), true},
		"2x cost run finished":   {cost(nil, finished), false},
		"2x costs out of bounds": {cost(stopped, stressOutcome{}), false},
	} {
		if tc.fail.summary == "" || errors.Is(tc.fail.runErr, stopped) != tc.errored {
			t.Errorf("%s: %q must count as a run error: %v, got %v", name, tc.fail.summary, tc.errored, tc.fail.runErr)
		}
	}
}

func TestAHoldoutRerunThatErroredIsNotRecordedAsALoss(t *testing.T) {
	var last int
	if v := w2JudgeOnLog(t, canonicalTestLog(t), "H_CLEAN", unlockWithInstances(&last, 0)); v.Status != StatusProvenValid {
		t.Fatalf("setup: the strategy must be proven when no run errors:\n%s", FormatVerdict(v))
	}
	for stopped, failing := range map[string]int{"2x cost run error": last, "+1 bar delay run error": last - 1, "mutated run failed": last - 2} {
		t.Run(stopped, func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			var made int
			v := w2JudgeOnLog(t, trialLog, "H_RERUN", unlockWithInstances(&made, failing))
			if v.Status != StatusRefuted || v.Holdout == nil || v.Holdout.Evaluated || v.Holdout.NetExcessTicks <= 0 {
				t.Fatalf("an errored rerun must leave the holdout unevaluated beside the metrics of the finished base run: %+v\n%s", v.Holdout, FormatVerdict(v))
			}
			if ce := v.Propositions[3].Counterexample; !strings.HasPrefix(ce, stopped) {
				t.Fatalf("P4 must name the run that stopped, got %q", ce)
			}
			log, err := forward.ReadTrialLog(trialLog.path)
			if err != nil {
				t.Fatal(err)
			}
			if res, ok := log.ResultOf(1); !ok || res.VerdictStatus != "HOLDOUT_NOT_EVALUATED" {
				t.Fatalf("recorded holdout result %+v (found=%v)", res, ok)
			}
			v.Status = StatusProvenValid
			v.Propositions[3].Passed = true
			v.Propositions[3].Counterexample = ""
			v.Holdout.Evaluated = true
			edited := w2WriteVerdict(t, filepath.Join(t.TempDir(), "edited.json"), v)
			if _, err := VerifyProvenReceipt(edited, trialLog.path, "multi_trade_event"); !errors.Is(err, ErrReceiptTrialLog) {
				t.Fatalf("an errored holdout edited to PROVEN_VALID must contradict the trial log, got %v", err)
			}
		})
	}
}
