package court

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func requestOnLog(trialLog TrialLog, tweak func(*TrialRequest)) TrialRequest {
	req := TrialRequest{
		HypothesisID: "H_REQUEST", PreregSHA256: strings.Repeat("c", 64), DataSHA256: strings.Repeat("d", 64),
		TrialLog: trialLog, Date: "2026-12-22",
		Stream: buildSyntheticEdgeStream(2024), StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config: defaultCourtTestConfig(),
	}
	tweak(&req)
	return req
}

func requireTrialRows(t *testing.T, trialLog TrialLog, want int) {
	t.Helper()
	log, err := forward.ReadTrialLog(trialLog.path)
	if err != nil || len(log.Trials) != want {
		t.Fatalf("trial log has %d rows, want %d, err=%v", len(log.Trials), want, err)
	}
}

func TestJudgeRefusesAHopelessRequestBeforeItCountsATrial(t *testing.T) {
	for name, tweak := range map[string]func(*TrialRequest){
		"negative idle rate":    func(r *TrialRequest) { r.Config.IdleCashRateBps = fixed.NewBps(-1) },
		"overflowing idle rate": func(r *TrialRequest) { r.Config.IdleCashRateBps = fixed.NewBps(math.MaxInt64) },
		"no cash":               func(r *TrialRequest) { r.Config.InitialCash = fixed.NewCash(0) },
		"negative cash":         func(r *TrialRequest) { r.Config.InitialCash = fixed.NewCash(-1) },
		"cash that cannot earn": func(r *TrialRequest) { r.Config.InitialCash = fixed.NewCash(math.MaxInt64) },
		"unknown accounting":    func(r *TrialRequest) { r.Config.Accounting = ledger.LotAccounting(7) },
		"participation cap":     func(r *TrialRequest) { r.Config.MaxParticipationBps = fixed.NewBps(fixed.BpsDenom + 1) },
		"account currency":      func(r *TrialRequest) { r.Config.Costs.Market = instrument.MarketUS },
		"benchmark":             func(r *TrialRequest) { r.Track, r.BenchmarkSymbol = TrackBetaAudit, "ABSENT" },
	} {
		t.Run(name, func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			if v, err := Judge(requestOnLog(trialLog, tweak)); err == nil {
				t.Errorf("judged as %s, want a refusal", v.Status)
			}
			requireTrialRows(t, trialLog, 0)
		})
	}
}

func TestJudgeCountsATrialBeforeTheStrategyRuns(t *testing.T) {
	trialLog, broken := canonicalTestLog(t), errors.New("strategy broke")
	_, err := Judge(requestOnLog(trialLog, func(r *TrialRequest) {
		r.StrategyFactory = func() engine.Strategy {
			return &funcTestStrat{name: "broken", fn: func(*engine.CausalContext) ([]execution.OrderRequest, error) { return nil, broken }}
		}
	}))
	if !errors.Is(err, broken) || errors.Is(err, ErrRefusedBeforeTrial) {
		t.Fatalf("got %v, want the strategy error", err)
	}
	requireTrialRows(t, trialLog, 1)
}

func holdoutRenamed(t *testing.T, keep string, change func(*pit.MarketBar)) *timeline.Stream {
	t.Helper()
	return holdoutBarsChanged(t, func(bar *pit.MarketBar) {
		if bar.Symbol == keep {
			change(bar)
			return
		}
		bar.Symbol = "X" + bar.Symbol
	})
}

func TestJudgeKeepsTheHoldoutSealedWhenItSharesNoTradableSymbol(t *testing.T) {
	shared := ""
	for f := range factsOf(buildSyntheticEdgeStream(2024)) {
		if f.Kind == timeline.FactBar {
			shared = f.Symbol
			break
		}
	}
	same := func(*pit.MarketBar) {}
	for name, tc := range map[string]struct {
		holdout   *timeline.Stream
		byFilings bool
		refused   bool
	}{
		"other symbols":                      {holdoutRenamed(t, "", same), false, true},
		"shared symbol never usable":         {holdoutRenamed(t, shared, func(bar *pit.MarketBar) { bar.VerifiedRaw = false }), false, true},
		"one shared symbol":                  {holdoutRenamed(t, shared, same), false, false},
		"other symbols of a filing strategy": {holdoutRenamed(t, "", same), true, false},
	} {
		t.Run(name, func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			v, err := Judge(requestOnLog(trialLog, func(r *TrialRequest) {
				r.UnlockHoldout, r.HoldoutStream, r.SelectsByFilings = true, tc.holdout, tc.byFilings
			}))
			if err != nil {
				t.Fatal(err)
			}
			log, err := forward.ReadTrialLog(trialLog.path)
			if err != nil || len(log.Trials) != 1 || log.Trials[0].HoldoutUnlocked == tc.refused {
				t.Fatalf("holdout refused should be %v: %+v err=%v\n%s", tc.refused, log.Trials, err, FormatVerdict(v))
			}
			if named := strings.Contains(v.Propositions[3].Counterexample, ErrNoSharedSymbol.Error()); named != tc.refused {
				t.Fatalf("refusal named=%v, want %v:\n%s", named, tc.refused, FormatVerdict(v))
			}
		})
	}
}
