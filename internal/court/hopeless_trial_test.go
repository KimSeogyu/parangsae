package court

import (
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
	develop := func(stream *timeline.Stream) func(*TrialRequest) {
		return func(r *TrialRequest) {
			r.Stream, r.Config.HoldoutStart = stream, timeline.MakeDate(2026, time.January, 1)
		}
	}
	for name, tweak := range map[string]func(*TrialRequest){
		"negative idle rate": func(r *TrialRequest) { r.Config.IdleCashRateBps = fixed.NewBps(-1) },
		"negative rate for one session": func(r *TrialRequest) {
			r.Stream, r.Config.IdleCashRateBps = firstSessionsOf(t, r.Stream, 1), fixed.NewBps(-1)
		},
		"overflowing idle rate": func(r *TrialRequest) { r.Config.IdleCashRateBps = fixed.NewBps(math.MaxInt64) },
		"no cash":               func(r *TrialRequest) { r.Config.InitialCash = fixed.NewCash(0) },
		"negative cash":         func(r *TrialRequest) { r.Config.InitialCash = fixed.NewCash(-1) },
		"cash that cannot earn": func(r *TrialRequest) { r.Config.InitialCash = fixed.NewCash(math.MaxInt64) },
		"unknown accounting":    func(r *TrialRequest) { r.Config.Accounting = ledger.LotAccounting(7) },
		"participation cap":     func(r *TrialRequest) { r.Config.MaxParticipationBps = fixed.NewBps(fixed.BpsDenom + 1) },
		"account currency":      func(r *TrialRequest) { r.Config.Costs.Market = instrument.MarketUS },
		"fill delay":            func(r *TrialRequest) { r.Config.FillDelayBars = 0 },
		"cost schedule":         func(r *TrialRequest) { r.Config.Costs.BuyFeeBps = fixed.NewBps(-1) },
		"benchmark":             func(r *TrialRequest) { r.Track, r.BenchmarkSymbol = TrackBetaAudit, "ABSENT" },
		"only later facts":      func(r *TrialRequest) { r.Stream = buildSyntheticEdgeStream(2025) },
		"only later facts in an audit": func(r *TrialRequest) {
			r.Stream, r.Track = buildSyntheticEdgeStream(2025), TrackBetaAudit
		},
		"no price":                   func(r *TrialRequest) { r.Stream = filingsOnly(t, r.Stream) },
		"unverified prices":          develop(holdoutBarsChanged(t, func(bar *pit.MarketBar) { bar.VerifiedRaw = false })),
		"book delta before snapshot": develop(holdoutFactsWith(t, holdoutBookFact(1, 1, false))),
	} {
		t.Run(name, func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			if v, err := Judge(requestOnLog(trialLog, tweak)); !errors.Is(err, ErrRefusedBeforeTrial) {
				t.Errorf("judged as %q with err=%v, want ErrRefusedBeforeTrial", v.Status, err)
			}
			requireTrialRows(t, trialLog, 0)
		})
	}
}

func TestJudgeCountsAnAuditOnlyWithThreeBenchmarkCloses(t *testing.T) {
	const benchmark = "069500"
	for closes, refused := range map[int]bool{2: true, 3: false} {
		t.Run(strconv.Itoa(closes), func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			_, err := Judge(requestOnLog(trialLog, func(r *TrialRequest) {
				facts := slices.Collect(factsOf(r.Stream))
				for i := range closes {
					facts = append(facts, mkCourtBarFact(uint64(90_000+i), timeline.MakeDate(2024, time.March, 4+i), benchmark, 10_000, 0, true))
				}
				r.Stream, r.Track, r.BenchmarkSymbol = streamOfFacts(t, facts), TrackBetaAudit, benchmark
			}))
			if errors.Is(err, ErrRefusedBeforeTrial) != refused || (err != nil) != refused {
				t.Fatalf("%d closes: refused should be %v, got %v", closes, refused, err)
			}
			requireTrialRows(t, trialLog, map[bool]int{true: 0, false: 1}[refused])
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
	others := holdoutRenamed(t, "", same)
	var barsOnly, withFilings []timeline.Fact
	for f := range factsOf(others) {
		if filing, isFiling := f.Payload.(pit.DisclosureRecord); isFiling {
			filing.StockCode = "X" + filing.StockCode
			f.Symbol, f.Payload = filing.StockCode, filing
		} else {
			barsOnly = append(barsOnly, f)
		}
		withFilings = append(withFilings, f)
	}
	if len(barsOnly) == 0 || len(withFilings) == len(barsOnly) {
		t.Fatalf("setup: want bars and filings, got %d bars of %d facts", len(barsOnly), len(withFilings))
	}
	for name, tc := range map[string]struct {
		holdout   *timeline.Stream
		later     *timeline.Stream
		byFilings bool
		refused   bool
	}{
		"other symbols":                                {holdout: others, refused: true},
		"shared symbol never usable":                   {holdout: holdoutRenamed(t, shared, func(bar *pit.MarketBar) { bar.VerifiedRaw = false }), refused: true},
		"shared only in facts after the dev period":    {holdout: others, later: others, refused: true},
		"one shared symbol":                            {holdout: holdoutRenamed(t, shared, same)},
		"other symbols that file":                      {holdout: streamOfFacts(t, withFilings), refused: true},
		"filing strategy without a filing":             {holdout: streamOfFacts(t, barsOnly), byFilings: true, refused: true},
		"filing strategy without a filer it can trade": {holdout: others, byFilings: true, refused: true},
		"filing strategy with new filers":              {holdout: streamOfFacts(t, withFilings), byFilings: true},
		"filing strategy with one shared symbol":       {holdout: holdoutRenamed(t, shared, same), byFilings: true},
	} {
		t.Run(name, func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			v, err := Judge(requestOnLog(trialLog, func(r *TrialRequest) {
				r.UnlockHoldout, r.HoldoutStream, r.SelectsByFilings = true, tc.holdout, tc.byFilings
				if tc.later != nil {
					r.Stream = streamOfFacts(t, slices.AppendSeq(slices.Collect(factsOf(r.Stream)), factsOf(tc.later)))
				}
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
