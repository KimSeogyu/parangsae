package court

import (
	"errors"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/forward"
)

type failsInHoldoutStrat struct{ multiTradeStrat }

func (s *failsInHoldoutStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	if ctx.Date().Year() >= 2025 {
		return nil, errors.New("strategy cannot read the holdout session")
	}
	return s.multiTradeStrat.OnDecision(ctx)
}

func TestTrialLogTellsAHoldoutRunThatErroredFromALosingOne(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*TrialRequest)
		want   string
	}{
		"strategy error": {func(req *TrialRequest) {
			w2Unlock(buildSyntheticEdgeStream(2025))(req)
			req.StrategyFactory = func() engine.Strategy { return &failsInHoldoutStrat{} }
		}, "HOLDOUT_NOT_EVALUATED"},
		"loss":  {w2Unlock(w2LosingStream(t, 2025)), "REFUTED"},
		"proof": {w2Unlock(buildSyntheticEdgeStream(2025)), "PROVEN_VALID"},
	} {
		t.Run(name, func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			v := w2JudgeOnLog(t, trialLog, "H_FIRST", tc.change)
			if tc.want != "PROVEN_VALID" && v.Status != StatusRefuted {
				t.Errorf("the verdict stays REFUTED, got %s", v.Status)
			}
			log, err := forward.ReadTrialLog(trialLog.path)
			if err != nil {
				t.Fatal(err)
			}
			if res, ok := log.ResultOf(1); !ok || res.VerdictStatus != tc.want {
				t.Fatalf("recorded holdout result %+v (found=%v), want status %s", res, ok, tc.want)
			}
			_, err = Judge(TrialRequest{
				HypothesisID: "H_SECOND", PreregSHA256: "other_prereg", TrialLog: trialLog,
				Stream: buildSyntheticEdgeStream(2024), StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
				Config: defaultCourtTestConfig(), UnlockHoldout: true, HoldoutStream: buildSyntheticEdgeStream(2025),
			})
			if !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
				t.Fatalf("the holdout counts as used whatever its result, got %v", err)
			}
		})
	}
}
