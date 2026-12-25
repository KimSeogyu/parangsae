package court

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type failsInHoldoutStrat struct {
	multiTradeStrat
	failYear int
}

func (s *failsInHoldoutStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if time.UnixMicro(ev.Value().TS.SourceAvailable).UTC().Year() >= s.failYear {
		return errors.New("strategy cannot read the holdout session")
	}
	return s.multiTradeStrat.OnFact(ev, view)
}

func TestTrialLogTellsAHoldoutRunThatErroredFromALosingOne(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdWinFacts, holdWinMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	holdLoseFacts, holdLoseMeta := buildLosingEdgeDataset(t, 2025, "holdout")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold_win.manifest.json", holdWinFacts, holdWinMeta)
	fac.addDataset("hold_lose.manifest.json", holdLoseFacts, holdLoseMeta)

	signer, kr := testKeyringAndSigner(t)

	for name, tc := range map[string]struct {
		holdManifest string
		factory      func() runtime.Strategy
		want         string
	}{
		"strategy error": {
			holdManifest: "hold_win.manifest.json",
			factory:      func() runtime.Strategy { return &failsInHoldoutStrat{failYear: 2025} },
			want:         "HOLDOUT_NOT_EVALUATED",
		},
		"loss": {
			holdManifest: "hold_lose.manifest.json",
			factory:      func() runtime.Strategy { return &multiTradeStrat{} },
			want:         "REFUTED",
		},
		"proof": {
			holdManifest: "hold_win.manifest.json",
			factory:      func() runtime.Strategy { return &multiTradeStrat{} },
			want:         "PROVEN_VALID",
		},
	} {
		t.Run(name, func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
			req.HypothesisID = "H_FIRST"
			req.TrialLog = trialLog
			req.PreregPath = preregPathFor(trialLog)
			req.PreregSHA256 = ""
			req.UnlockHoldout = true
			req.HoldoutManifestPath = tc.holdManifest
			req.HoldoutStart = "2025-01-01"
			req.HoldoutEnd = "2025-12-31"
			req.StrategyFactory = tc.factory
			req.ReceiptSigner = signer
			req.ReceiptKeyring = &kr

			v, err := Judge(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != "PROVEN_VALID" && v.Status != StatusRefuted {
				t.Errorf("verdict stays REFUTED, got %s", v.Status)
			}
			log, err := forward.ReadTrialLog(trialLog.path)
			if err != nil {
				t.Fatal(err)
			}
			if res, ok := log.ResultOf(1); !ok || res.VerdictStatus != tc.want {
				t.Fatalf("recorded holdout result %+v (found=%v), want status %s", res, ok, tc.want)
			}

			req2 := req
			req2.HypothesisID = "H_SECOND"
			if _, err := Judge(context.Background(), req2); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
				t.Fatalf("holdout must count as used whatever its result, got %v", err)
			}
		})
	}
}

func buildLosingEdgeDataset(t *testing.T, year int, split string) ([]timeline.Fact, forward.ManifestMeta) {
	t.Helper()
	facts, meta := buildSyntheticEdgeDataset(t, year, split)
	for i, f := range facts {
		if b, ok := f.Bar(); ok && b.Close.Cmp(mustInt128(11_500)) == 0 {
			loss := mustInt128(9_000)
			b.Open, b.High, b.Low, b.Close, b.PrevClose = loss, loss, loss, loss, loss
			facts[i] = timeline.NewBarFact(f.TS, f.InstrumentKey, b)
		}
	}
	return facts, meta
}
