package court

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"parangsae/internal/engine"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type multiTradeStrat struct {
	held bool
	seq  int
}

func (s *multiTradeStrat) Name() string { return "multi_trade_event" }

func (s *multiTradeStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	discs := ctx.ActiveDisclosures()
	d := ctx.Date()
	if !s.held && len(discs) > s.seq {
		s.held = true
		s.seq = len(discs)
		q, _ := fixed.QtyFromInt(100)
		return []execution.OrderRequest{{
			ClientOrderID: "buy-" + d.Compact(),
			Symbol:        "005930",
			Market:        instrument.MarketKRXKOSPI,
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           q,
		}}, nil
	}
	if s.held {
		b, ok := ctx.LatestBar("005930")
		if ok && b.RawClose.Ticks() >= 11_000*fixed.Scale {
			s.held = false
			q, _ := fixed.QtyFromInt(100)
			return []execution.OrderRequest{{
				ClientOrderID: "sell-" + d.Compact(),
				Symbol:        "005930",
				Market:        instrument.MarketKRXKOSPI,
				Side:          ledger.SideSell,
				Type:          execution.OrderMarket,
				Qty:           q,
			}}, nil
		}
	}
	return nil, nil
}

type funcTestStrat struct {
	name string
	fn   func(ctx *engine.CausalContext) ([]execution.OrderRequest, error)
}

func (s *funcTestStrat) Name() string {
	if s.name == "" {
		return "func_test_strat"
	}
	return s.name
}

func (s *funcTestStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	return s.fn(ctx)
}

func buildSyntheticEdgeStream(startYear int) *timeline.Stream {
	var facts []timeline.Fact
	seq := uint64(1)
	mkBar := func(d timeline.Date, px int64) {
		p, _ := fixed.PriceFromInt(px)
		vol, _ := fixed.QtyFromInt(50_000)
		ts := timeline.Timestamps{
			Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
		}
		facts = append(facts, timeline.Fact{
			TS: ts, Seq: seq, Symbol: "005930", Kind: timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
				RawOpen: p, RawHigh: p, RawLow: p, RawClose: p, PrevClose: p, AdjClose: p,
				Volume: vol, VerifiedRaw: true,
			},
		})
		seq++
	}
	mkDisc := func(d timeline.Date, id string) {
		ts := timeline.Timestamps{
			Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
		}
		facts = append(facts, timeline.Fact{
			TS: ts, Seq: seq, Symbol: "005930", Kind: timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{RceptNo: id, StockCode: "005930", EventTs: ts.Event, AvailableTs: ts.Available},
		})
		seq++
	}

	base := timeline.MakeDate(startYear, time.March, 4)
	cycle := []int64{10_000, 10_000, 10_000, 11_500, 11_500, 11_500}
	var prices []int64
	for c := 0; c < 5; c++ {
		prices = append(prices, cycle...)
	}
	cur := base
	for i, px := range prices {
		for !instrument.IsKRXTradingDay(cur) {
			cur = cur.AddDays(1)
		}
		mkBar(cur, px)
		if i%6 == 0 {
			mkDisc(cur, fmt.Sprintf("RCEPT-%d-%s", startYear, cur.Compact()))
		}
		cur = cur.AddDays(1)
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		panic(err)
	}
	return s
}

func defaultCourtTestConfig() engine.RunConfig {
	initCash, _ := fixed.CashFromInt(5_000_000)
	return engine.RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		IdleCashRateBps: fixed.NewBps(350),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
	}
}

func mkCourtBarFact(seq uint64, d timeline.Date, sym string, px, adj int64, verified bool) timeline.Fact {
	p, _ := fixed.PriceFromInt(px)
	pa, _ := fixed.PriceFromInt(adj)
	vol, _ := fixed.QtyFromInt(50_000)
	ts := timeline.Timestamps{
		Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
		Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
	}
	return timeline.Fact{
		TS: ts, Seq: seq, Symbol: sym, Kind: timeline.FactBar,
		Payload: pit.MarketBar{
			Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI,
			RawOpen: p, RawHigh: p, RawLow: p, RawClose: p, PrevClose: p, AdjClose: pa,
			Volume: vol, VerifiedRaw: verified,
		},
	}
}

func TestCourtFourPropositionsDevAndHoldout(t *testing.T) {
	devStream := buildSyntheticEdgeStream(2024)
	holdStream := buildSyntheticEdgeStream(2025)
	cfg := defaultCourtTestConfig()

	noHoldoutCfg := cfg
	noHoldoutCfg.HoldoutStart = timeline.Date{}
	if _, err := Judge(TrialRequest{
		HypothesisID:    "H1_EVENT",
		PreregSHA256:    "deadbeef12345678",
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          noHoldoutCfg,
	}); !errors.Is(err, ErrMissingHoldoutStart) {
		t.Fatalf("expected ErrMissingHoldoutStart, got %v", err)
	}

	if _, err := Judge(TrialRequest{
		HypothesisID:    "H1_EVENT",
		PreregSHA256:    "deadbeef12345678",
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   holdStream,
	}); !errors.Is(err, ErrMissingTrialLog) {
		t.Fatalf("expected ErrMissingTrialLog without TrialLogPath, got %v", err)
	}

	trialLogPath := filepath.Join(t.TempDir(), "trials.jsonl")
	devOnly, err := Judge(TrialRequest{
		HypothesisID:    "H1_EVENT",
		PreregSHA256:    "deadbeef12345678",
		DataSHA256:      "dev_sha_1",
		TrialLogPath:    trialLogPath,
		Date:            "2026-12-21",
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
	})
	if err != nil {
		t.Fatalf("dev Judge error: %v", err)
	}
	if devOnly.StrategyName != "multi_trade_event" {
		t.Fatalf("unexpected StrategyName: %q", devOnly.StrategyName)
	}
	if devOnly.CumulativeTrialsM != 1 {
		t.Fatalf("expected M=1 on first trial, got %d", devOnly.CumulativeTrialsM)
	}
	if devOnly.Appendix.DSR < MinDeflatedSharpeProb {
		t.Fatalf("expected dev DSR >= %.2f at M=1, got %.4f", MinDeflatedSharpeProb, devOnly.Appendix.DSR)
	}
	if devOnly.Holdout != nil {
		t.Fatalf("dev-only verdict must leave Holdout nil")
	}
	if devOnly.Status != StatusRefuted || !devOnly.Propositions[0].Passed || !devOnly.Propositions[1].Passed || !devOnly.Propositions[2].Passed || devOnly.Propositions[3].Passed {
		t.Fatalf("dev-only must pass P1..P3 and keep P4 FALSE until holdout:\n%s", FormatVerdict(devOnly))
	}

	full, err := Judge(TrialRequest{
		HypothesisID:    "H1_EVENT",
		PreregSHA256:    "deadbeef12345678",
		DataSHA256:      "dev_sha_1",
		HoldoutSHA256:   "hold_sha_1",
		TrialLogPath:    trialLogPath,
		Date:            "2026-12-21",
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   holdStream,
	})
	if err != nil {
		t.Fatalf("holdout Judge error: %v", err)
	}
	if full.Status != StatusProvenValid {
		t.Fatalf("expected PROVEN_VALID with holdout:\n%s", FormatVerdict(full))
	}
	if full.CumulativeTrialsM != 2 {
		t.Fatalf("expected M to increment by 1 to 2, got %d", full.CumulativeTrialsM)
	}
	if full.Holdout == nil || !full.Holdout.Evaluated || full.Holdout.NetExcessTicks <= 0 {
		t.Fatalf("expected evaluated positive HoldoutMetrics, got %+v", full.Holdout)
	}
	if !strings.Contains(FormatVerdict(full), "VERDICT: PROVEN_VALID") {
		t.Fatalf("unexpected formatted verdict")
	}

	rawJSON, err := MarshalVerdictJSON(full)
	if err != nil {
		t.Fatalf("MarshalVerdictJSON failed: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal verdict JSON: %v", err)
	}
	if decoded["strategy_name"] != "multi_trade_event" || decoded["status"] != string(StatusProvenValid) {
		t.Fatalf("unexpected JSON fields: %+v", decoded)
	}
	if _, hasHoldout := decoded["holdout"]; !hasHoldout {
		t.Fatalf("expected holdout object in marshaled verdict JSON")
	}

	badNaN := full
	badNaN.Appendix.DSR = math.NaN()
	if _, err := MarshalVerdictJSON(badNaN); !errors.Is(err, ErrNonFiniteMetric) {
		t.Fatalf("expected ErrNonFiniteMetric for NaN appendix, got %v", err)
	}
	badHoldInf := full
	hmCopy := *full.Holdout
	hmCopy.Appendix.AnnualSharpe = math.Inf(1)
	badHoldInf.Holdout = &hmCopy
	if _, err := MarshalVerdictJSON(badHoldInf); !errors.Is(err, ErrNonFiniteMetric) {
		t.Fatalf("expected ErrNonFiniteMetric for Inf holdout appendix, got %v", err)
	}
}

func TestP1CausalityAdversarialPeeksAndWindowClamping(t *testing.T) {
	cfg := defaultCourtTestConfig()

	t.Run("mutate_future_fact_all_payloads", func(t *testing.T) {
		d := timeline.MakeDate(2024, time.May, 2)
		barFact := mkCourtBarFact(1, d, "005930", 10_000, 12_000, true)
		mutBar := mutateFutureFact(barFact).Payload.(pit.MarketBar)
		if mutBar.RawOpen.Ticks() != 999_000*fixed.Scale ||
			mutBar.RawHigh.Ticks() != 999_000*fixed.Scale ||
			mutBar.RawLow.Ticks() != 999_000*fixed.Scale ||
			mutBar.RawClose.Ticks() != 999_000*fixed.Scale ||
			mutBar.PrevClose.Ticks() != 888_000*fixed.Scale ||
			mutBar.AdjClose.Ticks() != 777_000*fixed.Scale ||
			mutBar.Volume.Ticks() != 1*fixed.Scale ||
			!mutBar.IsHalted ||
			!mutBar.IsDelisted {
			t.Fatalf("unexpected mutated MarketBar: %+v", mutBar)
		}

		discFact := timeline.Fact{
			Kind: timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{
				RceptNo:    "R1",
				Supersedes: "R0",
				ReportName: "ORIG",
				Payload:    123,
			},
		}
		mutDisc := mutateFutureFact(discFact).Payload.(pit.DisclosureRecord)
		if mutDisc.ReportName != "MUTATED_FUTURE_DISCLOSURE" || mutDisc.Supersedes != "" || mutDisc.Payload != "MUTATED_PAYLOAD" {
			t.Fatalf("unexpected mutated DisclosureRecord: %+v", mutDisc)
		}

		caFact := timeline.Fact{
			Symbol: "005930",
			Kind:   timeline.FactCorpAction,
			Payload: ledger.CorpAction{
				Date:              d,
				Symbol:            "005930",
				Kind:              ledger.CorpSplit,
				Num:               2,
				Den:               1,
				EntitlementSymbol: "005930R",
			},
		}
		mutCA := mutateFutureFact(caFact).Payload.(ledger.CorpAction)
		if mutCA.Kind != ledger.CorpCashDividend ||
			mutCA.CashPerShare.Ticks() != 555_000*fixed.Scale ||
			mutCA.Num != 1 ||
			mutCA.Den != 1 ||
			mutCA.EntitlementSymbol != "" {
			t.Fatalf("unexpected mutated CorpAction: %+v", mutCA)
		}
	})

	t.Run("adj_close_peek_caught", func(t *testing.T) {
		d0 := timeline.MakeDate(2024, time.May, 2)
		d1 := timeline.MakeDate(2024, time.May, 3)
		d2 := timeline.MakeDate(2024, time.May, 7)
		s, err := timeline.NewStream([]timeline.Fact{
			mkCourtBarFact(1, d0, "005930", 10_000, 10_000, true),
			mkCourtBarFact(2, d1, "005930", 10_000, 15_000, true),
			mkCourtBarFact(3, d2, "005930", 10_000, 15_000, true),
		})
		if err != nil {
			t.Fatal(err)
		}
		var leakedAdjTicks atomic.Int64
		var sawMutatedAdj777 atomic.Bool
		verdict, err := Judge(TrialRequest{
			HypothesisID:      "H_ADJ_PEEK",
			PreregSHA256:      "sha_adj",
			CumulativeTrialsM: 1,
			Stream:            s,
			Config:            cfg,
			StrategyFactory: func() engine.Strategy {
				return &funcTestStrat{
					name: "adj_peek",
					fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
						b, ok := ctx.LatestBar("005930")
						if !ok {
							return nil, nil
						}
						if b.AdjClose.Ticks() == 777_000*fixed.Scale {
							sawMutatedAdj777.Store(true)
						}
						if ctx.Date() == d1 && b.AdjClose.Ticks() == 15_000*fixed.Scale {
							leakedAdjTicks.Store(b.AdjClose.Ticks())
						}
						if ctx.Date() == d0 && leakedAdjTicks.Load() >= 15_000*fixed.Scale {
							q, _ := fixed.QtyFromInt(10)
							return []execution.OrderRequest{{
								ClientOrderID: "peek-adj-buy",
								Symbol:        "005930",
								Market:        instrument.MarketKRXKOSPI,
								Side:          ledger.SideBuy,
								Type:          execution.OrderMarket,
								Qty:           q,
							}}, nil
						}
						return nil, nil
					},
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !sawMutatedAdj777.Load() {
			t.Fatalf("expected P1 to mutate future MarketBar.AdjClose to 777,000")
		}
		if verdict.Propositions[0].Passed || verdict.Status != StatusRefuted {
			t.Fatalf("expected P1 to catch AdjClose future peek:\n%s", FormatVerdict(verdict))
		}
	})

	t.Run("corp_action_peek_caught", func(t *testing.T) {
		d0 := timeline.MakeDate(2024, time.May, 2)
		d1 := timeline.MakeDate(2024, time.May, 3)
		d2 := timeline.MakeDate(2024, time.May, 7)
		tsCA := timeline.Timestamps{
			Event:     timeline.NewEventTs(d2.KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(d2.KSTMarketCloseMicros()),
		}
		s, err := timeline.NewStream([]timeline.Fact{
			mkCourtBarFact(1, d0, "005930", 10_000, 10_000, true),
			mkCourtBarFact(2, d1, "005930", 10_000, 10_000, true),
			mkCourtBarFact(3, d2, "005930", 5_000, 10_000, true),
			{
				TS: tsCA, Seq: 4, Symbol: "005930", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{
					Date:   d2,
					Symbol: "005930",
					Kind:   ledger.CorpSplit,
					Num:    2,
					Den:    1,
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		var sawFutureSplit atomic.Bool
		var sawMutatedDiv555 atomic.Bool
		verdict, err := Judge(TrialRequest{
			HypothesisID:      "H_CA_PEEK",
			PreregSHA256:      "sha_ca",
			CumulativeTrialsM: 1,
			Stream:            s,
			Config:            cfg,
			StrategyFactory: func() engine.Strategy {
				return &funcTestStrat{
					name: "ca_peek",
					fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
						for _, cf := range ctx.StepFacts() {
							f := cf.Value()
							if f.Kind == timeline.FactCorpAction {
								if act, ok := f.Payload.(ledger.CorpAction); ok {
									if act.Kind == ledger.CorpSplit && act.Num == 2 {
										sawFutureSplit.Store(true)
									}
									if act.Kind == ledger.CorpCashDividend && act.CashPerShare.Ticks() == 555_000*fixed.Scale {
										sawMutatedDiv555.Store(true)
									}
								}
							}
						}
						if ctx.Date() == d0 && sawFutureSplit.Load() {
							q, _ := fixed.QtyFromInt(10)
							return []execution.OrderRequest{{
								ClientOrderID: "peek-ca-buy",
								Symbol:        "005930",
								Market:        instrument.MarketKRXKOSPI,
								Side:          ledger.SideBuy,
								Type:          execution.OrderMarket,
								Qty:           q,
							}}, nil
						}
						return nil, nil
					},
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !sawMutatedDiv555.Load() {
			t.Fatalf("expected P1 to mutate future FactCorpAction to 555,000 KRW dividend")
		}
		if verdict.Propositions[0].Passed || verdict.Status != StatusRefuted {
			t.Fatalf("expected P1 to catch FactCorpAction peek:\n%s", FormatVerdict(verdict))
		}
	})

	t.Run("len_times_2_future_peek_caught", func(t *testing.T) {
		if got := causalityCutoffIndices(2); len(got) != 1 || got[0] != 0 {
			t.Fatalf("expected causalityCutoffIndices(2) == [0], got %v", got)
		}
		d0 := timeline.MakeDate(2024, time.May, 2)
		d1 := timeline.MakeDate(2024, time.May, 3)
		s, err := timeline.NewStream([]timeline.Fact{
			mkCourtBarFact(1, d0, "005930", 10_000, 10_000, true),
			mkCourtBarFact(2, d1, "005930", 12_000, 12_000, true),
		})
		if err != nil {
			t.Fatal(err)
		}
		var sawMutatedT1 atomic.Bool
		var leakedT1 atomic.Bool
		verdict, err := Judge(TrialRequest{
			HypothesisID:      "H_LEN2",
			PreregSHA256:      "sha_len2",
			CumulativeTrialsM: 1,
			Stream:            s,
			Config:            cfg,
			StrategyFactory: func() engine.Strategy {
				return &funcTestStrat{
					name: "len2_peek",
					fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
						b, _ := ctx.LatestBar("005930")
						if ctx.Date() == d1 {
							if b.RawClose.Ticks() == 999_000*fixed.Scale {
								sawMutatedT1.Store(true)
							} else {
								leakedT1.Store(true)
							}
						}
						if ctx.Date() == d0 && leakedT1.Load() {
							q, _ := fixed.QtyFromInt(5)
							return []execution.OrderRequest{{
								ClientOrderID: "len2-buy",
								Symbol:        "005930",
								Market:        instrument.MarketKRXKOSPI,
								Side:          ledger.SideBuy,
								Type:          execution.OrderMarket,
								Qty:           q,
							}}, nil
						}
						return nil, nil
					},
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !sawMutatedT1.Load() {
			t.Fatalf("expected len(times)==2 cutoff=0 to mutate t1 bar")
		}
		if verdict.Propositions[0].Passed || verdict.Status != StatusRefuted {
			t.Fatalf("expected P1 to catch len(times)==2 future peek:\n%s", FormatVerdict(verdict))
		}
	})

	t.Run("combined_dev_holdout_stream_clamps_cutoffs_to_active_window", func(t *testing.T) {
		var facts []timeline.Fact
		seq := uint64(1)
		d0 := timeline.MakeDate(2024, time.May, 2)
		d1 := timeline.MakeDate(2024, time.May, 3)
		facts = append(facts, mkCourtBarFact(seq, d0, "005930", 10_000, 10_000, true))
		seq++
		facts = append(facts, mkCourtBarFact(seq, d1, "005930", 11_000, 11_000, true))
		seq++

		cur := timeline.MakeDate(2025, time.January, 2)
		for k := 0; k < 20; k++ {
			for !instrument.IsKRXTradingDay(cur) {
				cur = cur.AddDays(1)
			}
			facts = append(facts, mkCourtBarFact(seq, cur, "005930", 12_000, 12_000, true))
			seq++
			cur = cur.AddDays(1)
		}
		combined, err := timeline.NewStream(facts)
		if err != nil {
			t.Fatal(err)
		}
		var sawMutatedDevBar atomic.Bool
		var leakedDevT1 atomic.Bool
		verdict, err := Judge(TrialRequest{
			HypothesisID:      "H_CLAMP",
			PreregSHA256:      "sha_clamp",
			CumulativeTrialsM: 1,
			Stream:            combined,
			Config:            cfg,
			StrategyFactory: func() engine.Strategy {
				return &funcTestStrat{
					name: "clamp_peek",
					fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
						b, _ := ctx.LatestBar("005930")
						if ctx.Date() == d1 {
							if b.RawClose.Ticks() == 999_000*fixed.Scale {
								sawMutatedDevBar.Store(true)
							} else {
								leakedDevT1.Store(true)
							}
						}
						if ctx.Date() == d0 && leakedDevT1.Load() {
							q, _ := fixed.QtyFromInt(5)
							return []execution.OrderRequest{{
								ClientOrderID: "clamp-buy",
								Symbol:        "005930",
								Market:        instrument.MarketKRXKOSPI,
								Side:          ledger.SideBuy,
								Type:          execution.OrderMarket,
								Qty:           q,
							}}, nil
						}
						return nil, nil
					},
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !sawMutatedDevBar.Load() {
			t.Fatalf("expected dev causality cutoffs to clamp to dev window (< HoldoutStart) and mutate d1")
		}
		if verdict.Propositions[0].Passed || verdict.Status != StatusRefuted {
			t.Fatalf("expected P1 to fail on dev window leak:\n%s", FormatVerdict(verdict))
		}
	})

	t.Run("first_prefix_diff_covers_pending_orders_fills_and_rejections", func(t *testing.T) {
		dt := timeline.NewDecisionTime(timeline.MakeDate(2024, time.May, 2).KSTMarketCloseMicros())
		d := timeline.MakeDate(2024, time.May, 2)
		px1, _ := fixed.PriceFromInt(10_000)
		px2, _ := fixed.PriceFromInt(10_100)
		q, _ := fixed.QtyFromInt(10)

		base := &engine.RunResult{
			EquityCurve: []engine.EquityPoint{{Date: d, DecisionTime: dt, Equity: fixed.NewCash(100), Cash: fixed.NewCash(50), PendingCash: fixed.NewCash(50)}},
			Decisions: []engine.DecisionRecord{{
				DecisionTime: dt,
				Orders:       []execution.OrderRequest{{ClientOrderID: "id1", Symbol: "005930", Side: ledger.SideBuy, Qty: q, ExpectedPrice: px1}},
			}},
			Fills:             []ledger.FillEvent{{Date: d, SettleDate: d, Symbol: "005930", Side: ledger.SideBuy, Qty: q, Price: px1}},
			FillDecisionTimes: []timeline.DecisionTime{dt},
			RejectedOrders:    []engine.RejectedOrder{{DecisionTime: dt, Date: d, ClientOrderID: "r1", Symbol: "005930", Side: ledger.SideBuy, Reason: "halted"}},
		}
		if diff := firstPrefixDiff(base, base, dt); diff != "" {
			t.Fatalf("identical result must have empty diff, got %q", diff)
		}

		diffPend := *base
		diffPend.EquityCurve = []engine.EquityPoint{{Date: d, DecisionTime: dt, Equity: fixed.NewCash(100), Cash: fixed.NewCash(50), PendingCash: fixed.NewCash(40)}}
		if firstPrefixDiff(base, &diffPend, dt) == "" {
			t.Fatalf("expected PendingCash diff to be detected")
		}

		diffOrd := *base
		diffOrd.Decisions = []engine.DecisionRecord{{
			DecisionTime: dt,
			Orders:       []execution.OrderRequest{{ClientOrderID: "id1", Symbol: "005930", Side: ledger.SideBuy, Qty: q, ExpectedPrice: px2}},
		}}
		if firstPrefixDiff(base, &diffOrd, dt) == "" {
			t.Fatalf("expected ExpectedPrice order diff to be detected")
		}

		diffFill := *base
		fee1, _ := fixed.NotionalFromInt(5)
		diffFill.Fills = []ledger.FillEvent{{Date: d, SettleDate: d, Symbol: "005930", Side: ledger.SideBuy, Qty: q, Price: px1, Fee: fee1}}
		if firstPrefixDiff(base, &diffFill, dt) == "" {
			t.Fatalf("expected FillEvent.Fee diff to be detected")
		}

		diffRej := *base
		diffRej.RejectedOrders = []engine.RejectedOrder{{DecisionTime: dt, Date: d, ClientOrderID: "r1", Symbol: "005930", Side: ledger.SideBuy, Reason: "limit_up_lock"}}
		if firstPrefixDiff(base, &diffRej, dt) == "" {
			t.Fatalf("expected RejectedOrder.Reason diff to be detected")
		}
	})
}

func TestP2RejectsUnverifiedMarkOnHeldPosition(t *testing.T) {
	initCash, _ := fixed.CashFromInt(1_000_000)
	led := ledger.New(initCash, ledger.AccountingFIFO)
	d := timeline.MakeDate(2024, time.May, 2)
	px, _ := fixed.PriceFromInt(10_000)
	qty, _ := fixed.QtyFromInt(10)
	zeroNotional, _ := fixed.NewNotional(0)
	if err := led.ApplyFill(ledger.FillEvent{
		Date:       d,
		SettleDate: d,
		Symbol:     "005930",
		Side:       ledger.SideBuy,
		Qty:        qty,
		Price:      px,
		Fee:        zeroNotional,
		Tax:        zeroNotional,
	}); err != nil {
		t.Fatal(err)
	}
	dt := timeline.NewDecisionTime(d.KSTMarketCloseMicros())

	unverifiedMarkRes := &engine.RunResult{
		FinalLedger:           led,
		Fills:                 []ledger.FillEvent{{Date: d, SettleDate: d, Symbol: "005930", Side: ledger.SideBuy, Qty: qty, Price: px}},
		FillDecisionTimes:     []timeline.DecisionTime{dt},
		AllFillsVerifiedRaw:   true,
		Marks:                 map[string]fixed.Price{"005930": px},
		VerifiedMarks:         map[string]bool{"005930": false},
		ZeroBasisEntitlements: map[string]bool{},
	}
	if err := led.VerifyConservation(unverifiedMarkRes.Marks); err != nil {
		t.Fatalf("precondition conservation must hold: %v", err)
	}
	p2Unverified := judgeAccountingAndFills(unverifiedMarkRes)
	if p2Unverified.Passed || !strings.Contains(p2Unverified.Counterexample, "005930") {
		t.Fatalf("expected P2 to reject unverified terminal mark on held position, got %+v", p2Unverified)
	}

	unverifiedFillRes := *unverifiedMarkRes
	unverifiedFillRes.VerifiedMarks = map[string]bool{"005930": true}
	unverifiedFillRes.AllFillsVerifiedRaw = false
	if p := judgeAccountingAndFills(&unverifiedFillRes); p.Passed {
		t.Fatalf("expected P2 to reject AllFillsVerifiedRaw=false")
	}

	mismatchTimesRes := *unverifiedMarkRes
	mismatchTimesRes.VerifiedMarks = map[string]bool{"005930": true}
	mismatchTimesRes.FillDecisionTimes = nil
	if p := judgeAccountingAndFills(&mismatchTimesRes); p.Passed {
		t.Fatalf("expected P2 to reject Fills/FillDecisionTimes length mismatch")
	}

	entLed := led.Clone()
	zeroPx, _ := fixed.NewPrice(0)
	if err := entLed.ApplyCorpAction(ledger.CorpAction{
		Date:              d,
		Symbol:            "005930",
		Kind:              ledger.CorpRightsEntitlement,
		Num:               1,
		Den:               2,
		CashPerShare:      zeroPx,
		EntitlementSymbol: "005930R",
	}); err != nil {
		t.Fatal(err)
	}
	validZeroEntRes := &engine.RunResult{
		FinalLedger:           entLed,
		Fills:                 unverifiedMarkRes.Fills,
		FillDecisionTimes:     unverifiedMarkRes.FillDecisionTimes,
		AllFillsVerifiedRaw:   true,
		Marks:                 map[string]fixed.Price{"005930": px, "005930R": zeroPx},
		VerifiedMarks:         map[string]bool{"005930": true},
		ZeroBasisEntitlements: map[string]bool{"005930R": true},
	}
	if p := judgeAccountingAndFills(validZeroEntRes); !p.Passed {
		t.Fatalf("expected valid zero-basis entitlement to pass P2, got %+v", p)
	}
}

func TestP3DefeatsSellOrderSplittingAndOpenMTMWinner(t *testing.T) {
	cfg := defaultCourtTestConfig()

	t.Run("defeats_four_way_sell_order_splitting", func(t *testing.T) {
		var facts []timeline.Fact
		seq := uint64(1)
		prices := []int64{10_000, 10_000, 10_000, 15_000, 15_000, 15_000, 15_000, 15_000, 15_000, 15_000}
		cur := timeline.MakeDate(2024, time.April, 1)
		var dates []timeline.Date
		for _, px := range prices {
			for !instrument.IsKRXTradingDay(cur) {
				cur = cur.AddDays(1)
			}
			dates = append(dates, cur)
			facts = append(facts, mkCourtBarFact(seq, cur, "005930", px, px, true))
			seq++
			cur = cur.AddDays(1)
		}
		stream, err := timeline.NewStream(facts)
		if err != nil {
			t.Fatal(err)
		}

		verdict, err := Judge(TrialRequest{
			HypothesisID:      "H_SPLIT_SELL",
			PreregSHA256:      "sha_split_sell",
			CumulativeTrialsM: 1,
			Stream:            stream,
			Config:            cfg,
			StrategyFactory: func() engine.Strategy {
				return &funcTestStrat{
					name: "four_way_sell_split",
					fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
						d := ctx.Date()
						if d == dates[0] {
							q, _ := fixed.QtyFromInt(100)
							return []execution.OrderRequest{{
								ClientOrderID: "buy-full",
								Symbol:        "005930",
								Market:        instrument.MarketKRXKOSPI,
								Side:          ledger.SideBuy,
								Type:          execution.OrderMarket,
								Qty:           q,
							}}, nil
						}
						for k := 3; k <= 6; k++ {
							if d == dates[k] {
								q, _ := fixed.QtyFromInt(25)
								return []execution.OrderRequest{{
									ClientOrderID: fmt.Sprintf("sell-part-%d", k),
									Symbol:        "005930",
									Market:        instrument.MarketKRXKOSPI,
									Side:          ledger.SideSell,
									Type:          execution.OrderMarket,
									Qty:           q,
									ReduceOnly:    true,
								}}, nil
							}
						}
						return nil, nil
					},
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if verdict.Appendix.TotalTrades != 1 {
			t.Fatalf("expected 4 partial sells to collapse into 1 Symbol Episode, got %d", verdict.Appendix.TotalTrades)
		}
		if verdict.Propositions[2].Passed || verdict.Status != StatusRefuted {
			t.Fatalf("expected P3 to defeat 4-way sell order-splitting:\n%s", FormatVerdict(verdict))
		}
	})

	t.Run("defeats_huge_open_unrealized_mtm_winner", func(t *testing.T) {
		var facts []timeline.Fact
		seq := uint64(1)
		cur := timeline.MakeDate(2024, time.April, 1)
		var dates []timeline.Date
		for i := 0; i < 10; i++ {
			for !instrument.IsKRXTradingDay(cur) {
				cur = cur.AddDays(1)
			}
			dates = append(dates, cur)
			pBig := int64(10_000)
			if i >= 4 {
				pBig = 25_000
			}
			pSmall := int64(10_000)
			if i >= 3 {
				pSmall = 10_200
			}
			facts = append(facts, mkCourtBarFact(seq, cur, "005930", pBig, pBig, true))
			seq++
			facts = append(facts, mkCourtBarFact(seq, cur, "000660", pSmall, pSmall, true))
			seq++
			facts = append(facts, mkCourtBarFact(seq, cur, "035420", pSmall, pSmall, true))
			seq++
			cur = cur.AddDays(1)
		}
		stream, err := timeline.NewStream(facts)
		if err != nil {
			t.Fatal(err)
		}

		verdict, err := Judge(TrialRequest{
			HypothesisID:      "H_OPEN_MTM",
			PreregSHA256:      "sha_open_mtm",
			CumulativeTrialsM: 1,
			Stream:            stream,
			Config:            cfg,
			StrategyFactory: func() engine.Strategy {
				return &funcTestStrat{
					name: "open_mtm_outlier",
					fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
						d := ctx.Date()
						if d == dates[0] {
							qBig, _ := fixed.QtyFromInt(100)
							qTiny, _ := fixed.QtyFromInt(1)
							return []execution.OrderRequest{
								{ClientOrderID: "buy-big-open", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qBig},
								{ClientOrderID: "buy-tiny-1", Symbol: "000660", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qTiny},
								{ClientOrderID: "buy-tiny-2", Symbol: "035420", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: qTiny},
							}, nil
						}
						if d == dates[4] {
							qTiny, _ := fixed.QtyFromInt(1)
							return []execution.OrderRequest{
								{ClientOrderID: "sell-tiny-1", Symbol: "000660", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: qTiny, ReduceOnly: true},
								{ClientOrderID: "sell-tiny-2", Symbol: "035420", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: qTiny, ReduceOnly: true},
							}, nil
						}
						return nil, nil
					},
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if verdict.Appendix.TotalTrades != 3 {
			t.Fatalf("expected 2 closed + 1 open MTM episode = 3 episodes, got %d", verdict.Appendix.TotalTrades)
		}
		if verdict.Propositions[2].Passed || verdict.Status != StatusRefuted {
			t.Fatalf("expected P3 drop_top1 to include open unrealized MTM winner and refute:\n%s", FormatVerdict(verdict))
		}
	})
}

func TestP4HoldoutPrechecksSingleShotSealAndDSRGates(t *testing.T) {
	devStream := buildSyntheticEdgeStream(2024)
	holdStream := buildSyntheticEdgeStream(2025)
	cfg := defaultCourtTestConfig()
	trialLogPath := filepath.Join(t.TempDir(), "trials.jsonl")

	badDevAsHoldout, err := Judge(TrialRequest{
		HypothesisID:    "H4_SEAL",
		PreregSHA256:    "prereg_sha_seal_1",
		TrialLogPath:    trialLogPath,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   devStream,
	})
	if err != nil {
		t.Fatalf("devStream-as-holdout must fail P4 cleanly without returning error: %v", err)
	}
	if badDevAsHoldout.Status != StatusRefuted || badDevAsHoldout.Propositions[3].Passed ||
		!strings.Contains(badDevAsHoldout.Propositions[3].Summary, "holdout stream empty or contains pre-holdout facts < HoldoutStart 00:00 KST") {
		t.Fatalf("expected pre-holdout timestamp P4 failure, got:\n%s", FormatVerdict(badDevAsHoldout))
	}

	devRcepts := collectDisclosureRcepts(devStream)
	var sampleDevRcept string
	for r := range devRcepts {
		sampleDevRcept = r
		break
	}
	holdDate := timeline.MakeDate(2025, time.January, 2)
	holdTS := timeline.Timestamps{
		Event:     timeline.NewEventTs(holdDate.KSTMarketCloseMicros()),
		Available: timeline.NewAvailableTs(holdDate.KSTMarketCloseMicros()),
	}
	overlapHoldStream, err := timeline.NewStream([]timeline.Fact{
		mkCourtBarFact(1, holdDate, "005930", 10_000, 10_000, true),
		{
			TS: holdTS, Seq: 2, Symbol: "005930", Kind: timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{RceptNo: sampleDevRcept, StockCode: "005930", EventTs: holdTS.Event, AvailableTs: holdTS.Available},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	badOverlap, err := Judge(TrialRequest{
		HypothesisID:    "H4_SEAL",
		PreregSHA256:    "prereg_sha_seal_1",
		TrialLogPath:    trialLogPath,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   overlapHoldStream,
	})
	if err != nil {
		t.Fatalf("overlapping RceptNo must fail P4 cleanly without returning error: %v", err)
	}
	if badOverlap.Status != StatusRefuted || badOverlap.Propositions[3].Passed ||
		!strings.Contains(badOverlap.Propositions[3].Counterexample, sampleDevRcept) {
		t.Fatalf("expected overlapping RceptNo P4 failure, got:\n%s", FormatVerdict(badOverlap))
	}

	trialsBeforeUnlock, err := forward.ReadTrials(trialLogPath)
	if err != nil || len(trialsBeforeUnlock) != 2 {
		t.Fatalf("expected 2 non-burning trial records, got len=%d err=%v", len(trialsBeforeUnlock), err)
	}
	for i, tr := range trialsBeforeUnlock {
		if tr.HoldoutUnlocked {
			t.Fatalf("precheck-failed trial %d must NOT burn HoldoutUnlocked: %+v", i, tr)
		}
	}

	proven, err := Judge(TrialRequest{
		HypothesisID:    "H4_SEAL",
		PreregSHA256:    "prereg_sha_seal_1",
		TrialLogPath:    trialLogPath,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   holdStream,
	})
	if err != nil {
		t.Fatalf("valid holdout unlock failed after non-burning prechecks: %v", err)
	}
	if proven.Status != StatusProvenValid || proven.CumulativeTrialsM != 3 {
		t.Fatalf("expected PROVEN_VALID at M=3:\n%s", FormatVerdict(proven))
	}

	if _, err := Judge(TrialRequest{
		HypothesisID:    "H4_SEAL",
		PreregSHA256:    "different_prereg_sha",
		TrialLogPath:    trialLogPath,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   holdStream,
	}); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
		t.Fatalf("expected forward.ErrHoldoutAlreadyUsed on second holdout unlock for same hypothesis, got %v", err)
	}

	if _, err := Judge(TrialRequest{
		HypothesisID:    "DIFFERENT_HYPOTHESIS",
		PreregSHA256:    "prereg_sha_seal_1",
		TrialLogPath:    trialLogPath,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   holdStream,
	}); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
		t.Fatalf("expected forward.ErrHoldoutAlreadyUsed on second holdout unlock for same prereg, got %v", err)
	}

	highTrials, err := Judge(TrialRequest{
		HypothesisID:      "H4_M10000",
		PreregSHA256:      "prereg_m10000",
		CumulativeTrialsM: 10_000,
		Stream:            devStream,
		StrategyFactory:   func() engine.Strategy { return &multiTradeStrat{} },
		Config:            cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !highTrials.Propositions[0].Passed || !highTrials.Propositions[1].Passed || !highTrials.Propositions[2].Passed {
		t.Fatalf("expected P1..P3 to pass at M=10_000:\n%s", FormatVerdict(highTrials))
	}
	if highTrials.Appendix.DSR >= MinDeflatedSharpeProb || highTrials.Propositions[3].Passed || highTrials.Status != StatusRefuted ||
		!strings.Contains(highTrials.Propositions[3].Summary, "deflated sharpe DSR=") {
		t.Fatalf("expected M=10_000 to fail DSR < 0.95 in P4, got DSR=%.4f:\n%s", highTrials.Appendix.DSR, FormatVerdict(highTrials))
	}

	capExceeded, err := Judge(TrialRequest{
		HypothesisID:      "H4_CAP",
		PreregSHA256:      "prereg_cap",
		CumulativeTrialsM: 5,
		MaxTrialsM:        3,
		Stream:            devStream,
		StrategyFactory:   func() engine.Strategy { return &multiTradeStrat{} },
		Config:            cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if capExceeded.Propositions[3].Passed || !strings.Contains(capExceeded.Propositions[3].Summary, "trial budget M exceeded prereg cap") {
		t.Fatalf("expected MaxTrialsM cap rejection, got:\n%s", FormatVerdict(capExceeded))
	}

	idleOnly, err := Judge(TrialRequest{
		HypothesisID:      "H4_IDLE_ZERO_TRADES",
		PreregSHA256:      "prereg_idle",
		CumulativeTrialsM: 1,
		Stream:            devStream,
		Config:            cfg,
		StrategyFactory: func() engine.Strategy {
			return &funcTestStrat{
				name: "noop_idle_cash",
				fn: func(*engine.CausalContext) ([]execution.OrderRequest, error) {
					return nil, nil
				},
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if idleOnly.Status != StatusRefuted || idleOnly.Appendix.TotalTrades != 0 || idleOnly.Appendix.DSR != 0 || idleOnly.Appendix.AnnualSharpe != 0 {
		t.Fatalf("expected 0-trade idle-cash run to return DSR==0, Sharpe==0, and REFUTED; got DSR=%v Sharpe=%v:\n%s",
			idleOnly.Appendix.DSR, idleOnly.Appendix.AnnualSharpe, FormatVerdict(idleOnly))
	}
	if idleOnly.Propositions[2].Passed || idleOnly.Propositions[3].Passed {
		t.Fatalf("expected 0-trade run to fail P3 and P4:\n%s", FormatVerdict(idleOnly))
	}
}
