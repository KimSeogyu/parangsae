package court

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"parangsae/internal/engine"
	"parangsae/internal/event"
	"parangsae/internal/event/tender"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type multiTradeStrat struct {
	heldSym string
	seq     int
}

func (s *multiTradeStrat) Name() string { return "multi_trade_event" }

func (s *multiTradeStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	discs := ctx.ActiveDisclosures()
	d := ctx.Date()
	if s.heldSym == "" && len(discs) > s.seq {
		sym := discs[len(discs)-1].StockCode
		s.heldSym = sym
		s.seq = len(discs)
		q, _ := fixed.QtyFromInt(100)
		return []execution.OrderRequest{{
			ClientOrderID: "buy-" + sym + "-" + d.Compact(),
			Symbol:        sym,
			Market:        instrument.MarketKRXKOSPI,
			Side:          ledger.SideBuy,
			Type:          execution.OrderMarket,
			Qty:           q,
		}}, nil
	}
	if s.heldSym != "" {
		b, ok := ctx.LatestBar(s.heldSym)
		if ok && b.RawClose.Ticks() >= 11_000*fixed.Scale {
			sym := s.heldSym
			s.heldSym = ""
			q, _ := fixed.QtyFromInt(100)
			return []execution.OrderRequest{{
				ClientOrderID: "sell-" + sym + "-" + d.Compact(),
				Symbol:        sym,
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
	syms := []string{"001010", "001110", "001210", "001310", "001410"}
	mkBar := func(d timeline.Date, sym string, px int64) {
		p, _ := fixed.PriceFromInt(px)
		vol, _ := fixed.QtyFromInt(50_000)
		ts := timeline.Timestamps{
			Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
		}
		facts = append(facts, timeline.Fact{
			TS: ts, Seq: seq, Symbol: sym, Kind: timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI,
				RawOpen: p, RawHigh: p, RawLow: p, RawClose: p, PrevClose: p,
				Volume: vol, VerifiedRaw: true,
			},
		})
		seq++
	}
	mkDisc := func(d timeline.Date, sym, id string) {
		ts := timeline.Timestamps{
			Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
		}
		facts = append(facts, timeline.Fact{
			TS: ts, Seq: seq, Symbol: sym, Kind: timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{RceptNo: id, StockCode: sym, EventTs: ts.Event, AvailableTs: ts.Available},
		})
		seq++
	}

	base := timeline.MakeDate(startYear, time.March, 4)
	cycle := []int64{10_000, 10_000, 10_000, 11_500, 11_500, 11_500}
	cur := base
	for c := 0; c < len(syms); c++ {
		sym := syms[c]
		for i, px := range cycle {
			for !instrument.IsKRXTradingDay(cur) {
				cur = cur.AddDays(1)
			}
			mkBar(cur, sym, px)
			if i == 0 {
				mkDisc(cur, sym, fmt.Sprintf("RCEPT-%d-%s-%s", startYear, sym, cur.Compact()))
			}
			cur = cur.AddDays(1)
		}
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

func mkCourtBarFact(seq uint64, d timeline.Date, sym string, px, _ int64, verified bool) timeline.Fact {
	p, _ := fixed.PriceFromInt(px)
	vol, _ := fixed.QtyFromInt(50_000)
	ts := timeline.Timestamps{
		Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
		Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
	}
	return timeline.Fact{
		TS: ts, Seq: seq, Symbol: sym, Kind: timeline.FactBar,
		Payload: pit.MarketBar{
			Date: d, Symbol: sym, Market: instrument.MarketKRXKOSPI,
			RawOpen: p, RawHigh: p, RawLow: p, RawClose: p, PrevClose: p,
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
	if devOnly.Status != StatusDevPass || !devOnly.Propositions[0].Passed || !devOnly.Propositions[1].Passed || !devOnly.Propositions[2].Passed || devOnly.Propositions[3].Passed {
		t.Fatalf("dev-only must be DEV_PASS: pass P1..P3 and keep P4 FALSE until holdout:\n%s", FormatVerdict(devOnly))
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
		if mutBar.RawOpen == barFact.Payload.(pit.MarketBar).RawOpen ||
			mutBar.RawHigh == barFact.Payload.(pit.MarketBar).RawHigh ||
			mutBar.RawLow == barFact.Payload.(pit.MarketBar).RawLow ||
			mutBar.RawClose == barFact.Payload.(pit.MarketBar).RawClose ||
			mutBar.PrevClose == barFact.Payload.(pit.MarketBar).PrevClose ||
			mutBar.Volume == barFact.Payload.(pit.MarketBar).Volume ||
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

		parsedFact := timeline.Fact{
			Kind: timeline.FactDisclosure,
			Payload: event.ParsedDisclosure{
				RceptNo:    "R2",
				Supersedes: "R1",
				ReportName: "ORIG_PARSED",
				Detail:     "ORIG_DETAIL",
			},
		}
		mutParsed := mutateFutureFact(parsedFact).Payload.(event.ParsedDisclosure)
		if mutParsed.ReportName != "MUTATED_FUTURE_DISCLOSURE" || mutParsed.Supersedes != "" || mutParsed.Detail != "MUTATED_DETAIL" {
			t.Fatalf("unexpected mutated ParsedDisclosure: %+v", mutParsed)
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
			mutCA.CashPerShare.Ticks() != 1*fixed.Scale ||
			mutCA.Num != 1 ||
			mutCA.Den != 1 ||
			mutCA.EntitlementSymbol != "" {
			t.Fatalf("unexpected mutated CorpAction: %+v", mutCA)
		}
	})

	t.Run("causal_500krw_180k_shares_post_cutoff_split_passes_p1", func(t *testing.T) {
		d0 := timeline.MakeDate(2024, time.May, 2)
		d1 := timeline.MakeDate(2024, time.May, 3)
		d2 := timeline.MakeDate(2024, time.May, 7)
		d3 := timeline.MakeDate(2024, time.May, 8)
		tsCA := timeline.Timestamps{
			Event:     timeline.NewEventTs(d3.KSTMarketOpenMicros()),
			Available: timeline.NewAvailableTs(d3.KSTMarketOpenMicros()),
		}
		s, err := timeline.NewStream([]timeline.Fact{
			mkCourtBarFact(1, d0, "005930", 500, 500, true),
			mkCourtBarFact(2, d1, "005930", 500, 500, true),
			mkCourtBarFact(3, d2, "005930", 500, 500, true),
			{
				TS: tsCA, Seq: 4, Symbol: "005930", Kind: timeline.FactCorpAction,
				Payload: ledger.CorpAction{
					Date:   d3,
					Symbol: "005930",
					Kind:   ledger.CorpSplit,
					Num:    2,
					Den:    1,
				},
			},
			mkCourtBarFact(5, d3, "005930", 250, 250, true),
		})
		if err != nil {
			t.Fatal(err)
		}
		bigCfg := cfg
		bigCfg.InitialCash, _ = fixed.CashFromInt(100_000_000)
		verdict, err := Judge(TrialRequest{
			HypothesisID:      "H_ASTRA19_500KRW",
			PreregSHA256:      "sha_500krw",
			CumulativeTrialsM: 1,
			Stream:            s,
			Config:            bigCfg,
			StrategyFactory: func() engine.Strategy {
				bought := false
				return &funcTestStrat{
					name: "causal_low_price_large_qty",
					fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
						if !bought && ctx.Date() == d0 {
							bought = true
							q, _ := fixed.QtyFromInt(180_000)
							return []execution.OrderRequest{{
								ClientOrderID: "buy-180k",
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
		if !verdict.Propositions[0].Passed {
			t.Fatalf("ASTRA-19: 100%% causal 500-KRW 180,000-share strategy falsely refuted on P1:\n%s", FormatVerdict(verdict))
		}
	})

	t.Run("stateless_non_causal_strategy_refuted_on_p1", func(t *testing.T) {
		d0 := timeline.MakeDate(2024, time.May, 2)
		d1 := timeline.MakeDate(2024, time.May, 3)
		d2 := timeline.MakeDate(2024, time.May, 7)
		s, err := timeline.NewStream([]timeline.Fact{
			mkCourtBarFact(1, d0, "005930", 10_000, 10_000, true),
			mkCourtBarFact(2, d1, "005930", 10_000, 10_000, true),
			mkCourtBarFact(3, d2, "005930", 12_000, 12_000, true),
		})
		if err != nil {
			t.Fatal(err)
		}
		var nonce atomic.Int64
		verdict, err := Judge(TrialRequest{
			HypothesisID:      "H_STATELESS_NONCAUSAL",
			PreregSHA256:      "sha_stateless",
			CumulativeTrialsM: 1,
			Stream:            s,
			Config:            cfg,
			StrategyFactory: func() engine.Strategy {
				runID := nonce.Add(1)
				return &funcTestStrat{
					name: "stateless_oracle_leak",
					fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
						if ctx.Date() == d0 && runID > 1 {
							q, _ := fixed.QtyFromInt(10)
							return []execution.OrderRequest{{
								ClientOrderID: "oracle-buy",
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
		if verdict.Propositions[0].Passed || verdict.Status != StatusRefuted {
			t.Fatalf("expected P1 to refute non-invariant prefix:\n%s", FormatVerdict(verdict))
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
		mutCheck, err := s.MutateFuture(mutateFutureFact).After(timeline.NewDecisionTime(d1.KSTMarketCloseMicros()))
		if err != nil {
			t.Fatal(err)
		}
		foundMutatedCA := false
		for _, cf := range mutCheck.CausalSlice(timeline.NewDecisionTime(d2.KSTMarketCloseMicros())) {
			if cf.Value().Kind == timeline.FactCorpAction {
				act := cf.Value().Payload.(ledger.CorpAction)
				if act.Kind == ledger.CorpCashDividend && act.CashPerShare.Ticks() == 1*fixed.Scale {
					foundMutatedCA = true
				}
			}
		}
		if !foundMutatedCA {
			t.Fatalf("expected MutateFuture to mutate post-cutoff FactCorpAction into overflow-safe 1 KRW dividend")
		}
		var sawFutureSplit atomic.Bool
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
						if ctx.Date() == d1 {
							leakedT1.Store(true)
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
		winDev := activeWindowStream(combined, cfg)
		if len(winDev.DecisionTimes()) != 2 {
			t.Fatalf("expected dev window to clamp combined stream to 2 decision times, got %d", len(winDev.DecisionTimes()))
		}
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
						if ctx.Date() == d1 {
							leakedDevT1.Store(true)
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

func TestASTRA04SplitFollowedByUnverifiedAndDelistedBarsRefutesP2(t *testing.T) {
	cfg := defaultCourtTestConfig()
	d0 := timeline.MakeDate(2024, time.May, 2)
	d1 := timeline.MakeDate(2024, time.May, 3)
	d2 := timeline.MakeDate(2024, time.May, 7)
	d3 := timeline.MakeDate(2024, time.May, 8)
	p10k, _ := fixed.PriceFromInt(10_000)
	p1k, _ := fixed.PriceFromInt(1_000)
	p100, _ := fixed.PriceFromInt(100)
	vol, _ := fixed.QtyFromInt(50_000)

	s, err := timeline.NewStream([]timeline.Fact{
		mkCourtBarFact(1, d0, "005930", 10_000, 10_000, true),
		mkCourtBarFact(2, d1, "005930", 10_000, 10_000, true),
		{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(d2.KSTMarketOpenMicros()), Available: timeline.NewAvailableTs(d2.KSTMarketOpenMicros())},
			Seq:    3,
			Symbol: "005930",
			Kind:   timeline.FactCorpAction,
			Payload: ledger.CorpAction{
				Date:   d2,
				Symbol: "005930",
				Kind:   ledger.CorpSplit,
				Num:    10,
				Den:    1,
			},
		},
		{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(d2.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d2.KSTMarketCloseMicros())},
			Seq:    4,
			Symbol: "005930",
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d2, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
				RawOpen: p1k, RawHigh: p1k, RawLow: p1k, RawClose: p1k, PrevClose: p10k,
				Volume: vol, VerifiedRaw: false,
			},
		},
		{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(d3.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(d3.KSTMarketCloseMicros())},
			Seq:    5,
			Symbol: "005930",
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: d3, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
				RawOpen: p100, RawHigh: p100, RawLow: p100, RawClose: p100, PrevClose: p1k,
				Volume: vol, IsDelisted: true, VerifiedRaw: false,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	verdict, err := Judge(TrialRequest{
		HypothesisID:      "H_ASTRA04",
		PreregSHA256:      "sha_astra04",
		CumulativeTrialsM: 1,
		Stream:            s,
		Config:            cfg,
		StrategyFactory: func() engine.Strategy {
			bought := false
			return &funcTestStrat{
				name: "buy_hold_split_delist",
				fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
					if !bought && ctx.Date() == d0 {
						bought = true
						q, _ := fixed.QtyFromInt(100)
						return []execution.OrderRequest{{
							ClientOrderID: "buy-100",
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
	if verdict.Status != StatusRefuted || verdict.Propositions[1].Passed {
		t.Fatalf("ASTRA-04: expected StatusRefuted with P2 == false, got:\n%s", FormatVerdict(verdict))
	}
}

func TestASTRA17SameSymbolReentryDefeatedBySymbolAggregatedDropTop1(t *testing.T) {
	cfg := defaultCourtTestConfig()
	var facts []timeline.Fact
	seq := uint64(1)
	cur := timeline.MakeDate(2024, time.April, 1)
	prices := []int64{10_000, 10_000, 10_000, 12_000, 12_000, 12_000, 12_000, 12_000, 14_500, 14_500, 14_500}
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
		HypothesisID:      "H_ASTRA17_REENTRY",
		PreregSHA256:      "sha_astra17",
		CumulativeTrialsM: 1,
		Stream:            stream,
		Config:            cfg,
		StrategyFactory: func() engine.Strategy {
			return &funcTestStrat{
				name: "same_symbol_one_bar_gap_reentry",
				fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
					q, _ := fixed.QtyFromInt(100)
					switch ctx.Date() {
					case dates[0]:
						return []execution.OrderRequest{{ClientOrderID: "b1", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q}}, nil
					case dates[3]:
						return []execution.OrderRequest{{ClientOrderID: "s1", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q, ReduceOnly: true}}, nil
					case dates[5]:
						return []execution.OrderRequest{{ClientOrderID: "b2", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q}}, nil
					case dates[8]:
						return []execution.OrderRequest{{ClientOrderID: "s2", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q, ReduceOnly: true}}, nil
					}
					return nil, nil
				},
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if verdict.Appendix.TotalTrades != 2 {
		t.Fatalf("expected 2 separate episodes on 005930, got %d", verdict.Appendix.TotalTrades)
	}
	if verdict.Propositions[2].Passed || !strings.Contains(verdict.Propositions[2].Summary, "top-1") {
		t.Fatalf("ASTRA-17: expected same-symbol 1-bar re-entry to fail symbol-aggregated drop_top1:\n%s", FormatVerdict(verdict))
	}
}

func TestASTRA05TrialLogDeferredBurnAndMarketDateBoundaries(t *testing.T) {
	devStream := buildSyntheticEdgeStream(2024)
	holdStream := buildSyntheticEdgeStream(2025)
	cfg := defaultCourtTestConfig()

	t.Run("trial_log_requires_hypothesis_and_prereg_upfront", func(t *testing.T) {
		trialLogPath := filepath.Join(t.TempDir(), "trials.jsonl")
		if _, err := Judge(TrialRequest{
			HypothesisID:    "",
			PreregSHA256:    "sha1",
			TrialLogPath:    trialLogPath,
			Stream:          devStream,
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          cfg,
		}); err == nil {
			t.Fatalf("expected error when TrialLogPath is set with empty HypothesisID")
		}
		if _, err := Judge(TrialRequest{
			HypothesisID:    "H_REQ_PREREG",
			PreregSHA256:    "",
			TrialLogPath:    trialLogPath,
			Stream:          devStream,
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          cfg,
		}); !errors.Is(err, forward.ErrMissingPrereg) {
			t.Fatalf("expected forward.ErrMissingPrereg when TrialLogPath is set with empty PreregSHA256, got %v", err)
		}
	})

	t.Run("failed_dev_run_with_unlock_holdout_increments_m_without_burning_holdout", func(t *testing.T) {
		trialLogPath := filepath.Join(t.TempDir(), "trials.jsonl")
		failedDev, err := Judge(TrialRequest{
			HypothesisID:  "H_DEFERRED_BURN",
			PreregSHA256:  "prereg_deferred_burn",
			HoldoutSHA256: "hold_sha_deferred",
			TrialLogPath:  trialLogPath,
			Stream:        devStream,
			Config:        cfg,
			UnlockHoldout: true,
			HoldoutStream: holdStream,
			StrategyFactory: func() engine.Strategy {
				return &funcTestStrat{
					name: "noop_fail_dev",
					fn: func(*engine.CausalContext) ([]execution.OrderRequest, error) {
						return nil, nil
					},
				}
			},
		})
		if err != nil {
			t.Fatalf("failed dev Judge returned unexpected error: %v", err)
		}
		if failedDev.Status != StatusRefuted || failedDev.Holdout != nil || failedDev.CumulativeTrialsM != 1 {
			t.Fatalf("expected refuted dev verdict with Holdout==nil and M==1, got M=%d Holdout=%+v:\n%s",
				failedDev.CumulativeTrialsM, failedDev.Holdout, FormatVerdict(failedDev))
		}
		trials, err := forward.ReadTrials(trialLogPath)
		if err != nil || len(trials) != 1 || trials[0].HoldoutUnlocked {
			t.Fatalf("expected 1 DEV_REFUTED record with HoldoutUnlocked==false, got %+v err=%v", trials, err)
		}

		proven, err := Judge(TrialRequest{
			HypothesisID:    "H_DEFERRED_BURN",
			PreregSHA256:    "prereg_deferred_burn",
			HoldoutSHA256:   "hold_sha_deferred",
			TrialLogPath:    trialLogPath,
			Stream:          devStream,
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          cfg,
			UnlockHoldout:   true,
			HoldoutStream:   holdStream,
		})
		if err != nil {
			t.Fatalf("subsequent valid holdout unlock failed because prior dev failure burned holdout: %v", err)
		}
		if proven.Status != StatusProvenValid || proven.CumulativeTrialsM != 2 {
			t.Fatalf("expected PROVEN_VALID at M=2:\n%s", FormatVerdict(proven))
		}

		if _, err := Judge(TrialRequest{
			HypothesisID:    "H_NEW_HYP",
			PreregSHA256:    "prereg_new_sha",
			HoldoutSHA256:   "hold_sha_deferred",
			TrialLogPath:    trialLogPath,
			Stream:          devStream,
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          cfg,
			UnlockHoldout:   true,
			HoldoutStream:   holdStream,
		}); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
			t.Fatalf("expected ErrHoldoutAlreadyUsed on reused (StrategyName, HoldoutSHA256), got %v", err)
		}
	})

	t.Run("holdout_rejects_pre_cutoff_bar_date_event_ts_and_2024_12_31_us_bar_while_dev_keeps_2024_12_31_us_bar", func(t *testing.T) {
		trialLogPath := filepath.Join(t.TempDir(), "trials_bounds.jsonl")
		dHold := timeline.MakeDate(2025, time.January, 2)
		dPreBar := timeline.MakeDate(2024, time.December, 20)
		dPreEvent := timeline.MakeDate(2024, time.June, 1)
		dUSDev := timeline.MakeDate(2024, time.December, 31)
		p100, _ := fixed.PriceFromInt(100)
		vol, _ := fixed.QtyFromInt(10_000)

		forgedBarDateHold, err := timeline.NewStream([]timeline.Fact{
			{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(dHold.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(dHold.KSTMarketCloseMicros())},
				Seq:    1,
				Symbol: "005930",
				Kind:   timeline.FactBar,
				Payload: pit.MarketBar{
					Date: dPreBar, Symbol: "005930", Market: instrument.MarketKRXKOSPI,
					RawOpen: p100, RawHigh: p100, RawLow: p100, RawClose: p100, PrevClose: p100,
					Volume: vol, VerifiedRaw: true,
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		v1, err := Judge(TrialRequest{
			HypothesisID:    "H_BOUNDS",
			PreregSHA256:    "prereg_bounds",
			TrialLogPath:    trialLogPath,
			Stream:          devStream,
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          cfg,
			UnlockHoldout:   true,
			HoldoutStream:   forgedBarDateHold,
		})
		if err != nil || v1.Propositions[3].Passed || v1.Status != StatusRefuted {
			t.Fatalf("expected 2024-12-20 MarketBar.Date inside HoldoutStream to fail P4, err=%v:\n%s", err, FormatVerdict(v1))
		}

		forgedEventTsHold, err := timeline.NewStream([]timeline.Fact{
			{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(dPreEvent.KSTMarketCloseMicros()), Available: timeline.NewAvailableTs(dHold.KSTMarketCloseMicros())},
				Seq:    1,
				Symbol: "005930",
				Kind:   timeline.FactDisclosure,
				Payload: pit.DisclosureRecord{
					RceptNo:     "20250102999999",
					StockCode:   "005930",
					EventTs:     timeline.NewEventTs(dPreEvent.KSTMarketCloseMicros()),
					AvailableTs: timeline.NewAvailableTs(dHold.KSTMarketCloseMicros()),
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		v2, err := Judge(TrialRequest{
			HypothesisID:    "H_BOUNDS",
			PreregSHA256:    "prereg_bounds",
			TrialLogPath:    trialLogPath,
			Stream:          devStream,
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          cfg,
			UnlockHoldout:   true,
			HoldoutStream:   forgedEventTsHold,
		})
		if err != nil || v2.Propositions[3].Passed || v2.Status != StatusRefuted {
			t.Fatalf("expected 2024-06-01 EventTs inside HoldoutStream to fail P4, err=%v:\n%s", err, FormatVerdict(v2))
		}

		usDec31Fact := timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(dUSDev.USMarketCloseMicros()), Available: timeline.NewAvailableTs(dUSDev.USMarketCloseMicros())},
			Seq:    999,
			Symbol: "AAPL",
			Kind:   timeline.FactBar,
			Payload: pit.MarketBar{
				Date: dUSDev, Symbol: "AAPL", Market: instrument.MarketUS,
				RawOpen: p100, RawHigh: p100, RawLow: p100, RawClose: p100, PrevClose: p100,
				Volume: vol, VerifiedRaw: true,
			},
		}
		usDec31Hold, err := timeline.NewStream([]timeline.Fact{usDec31Fact})
		if err != nil {
			t.Fatal(err)
		}
		v3, err := Judge(TrialRequest{
			HypothesisID:    "H_BOUNDS",
			PreregSHA256:    "prereg_bounds",
			TrialLogPath:    trialLogPath,
			Stream:          devStream,
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          cfg,
			UnlockHoldout:   true,
			HoldoutStream:   usDec31Hold,
		})
		if err != nil || v3.Propositions[3].Passed || v3.Status != StatusRefuted {
			t.Fatalf("expected 2024-12-31 MarketUS bar inside HoldoutStream to fail P4, err=%v:\n%s", err, FormatVerdict(v3))
		}

		dUSJan2 := timeline.MakeDate(2025, time.January, 2)
		usMixedStream, err := timeline.NewStream([]timeline.Fact{
			usDec31Fact,
			{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(dUSJan2.USMarketCloseMicros()), Available: timeline.NewAvailableTs(dUSJan2.USMarketCloseMicros())},
				Seq:    1000,
				Symbol: "AAPL",
				Kind:   timeline.FactBar,
				Payload: pit.MarketBar{
					Date: dUSJan2, Symbol: "AAPL", Market: instrument.MarketUS,
					RawOpen: p100, RawHigh: p100, RawLow: p100, RawClose: p100, PrevClose: p100,
					Volume: vol, VerifiedRaw: true,
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		var sawDec31, sawJan2 atomic.Bool
		_, err = Judge(TrialRequest{
			HypothesisID:      "H_US_DEV_FILTER",
			PreregSHA256:      "prereg_us_dev",
			CumulativeTrialsM: 1,
			Stream:            usMixedStream,
			Config:            cfg,
			StrategyFactory: func() engine.Strategy {
				return &funcTestStrat{
					name: "us_dev_boundary_probe",
					fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
						if b, ok := ctx.LatestBar("AAPL"); ok {
							if b.Date == dUSDev {
								sawDec31.Store(true)
							}
							if b.Date == dUSJan2 {
								sawJan2.Store(true)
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
		if !sawDec31.Load() || sawJan2.Load() {
			t.Fatalf("expected 2024-12-31 MarketUS bar to stay in Dev and 2025-01-02 to be excluded; sawDec31=%v sawJan2=%v", sawDec31.Load(), sawJan2.Load())
		}
	})
}

func TestAstraR203JudgeCanonicalHoldoutStreamSealDefeatsEmptyAndSpoofedSHA(t *testing.T) {
	devStream := buildSyntheticEdgeStream(2024)
	holdStream := buildSyntheticEdgeStream(2025)
	cfg := defaultCourtTestConfig()
	trialLogPath := filepath.Join(t.TempDir(), "r203_trials.jsonl")

	shot1, err := Judge(TrialRequest{
		HypothesisID:    "H_EMPTY_SHA_1",
		PreregSHA256:    strings.Repeat("1", 64),
		HoldoutSHA256:   "",
		TrialLogPath:    trialLogPath,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   holdStream,
	})
	if err != nil || shot1.Status != StatusProvenValid || shot1.Holdout == nil || !shot1.Holdout.Evaluated {
		t.Fatalf("expected Shot 1 holdout unlock with empty HoldoutSHA256 to compute canonical stream digest and pass, got err=%v:\n%s", err, FormatVerdict(shot1))
	}

	if _, err := Judge(TrialRequest{
		HypothesisID:    "H_EMPTY_SHA_2",
		PreregSHA256:    strings.Repeat("2", 64),
		HoldoutSHA256:   "",
		TrialLogPath:    trialLogPath,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   holdStream,
	}); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
		t.Fatalf("ASTRA-R2-03: Shot 2 on identical HoldoutStream with empty HoldoutSHA256 must fail with ErrHoldoutAlreadyUsed, got %v", err)
	}

	spoofLogPath := filepath.Join(t.TempDir(), "r203_spoof.jsonl")
	if _, err := Judge(TrialRequest{
		HypothesisID:    "H_SPOOF_1",
		PreregSHA256:    strings.Repeat("a", 64),
		HoldoutSHA256:   strings.Repeat("c", 64),
		TrialLogPath:    spoofLogPath,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   holdStream,
	}); err != nil {
		t.Fatalf("spoof shot 1 failed: %v", err)
	}
	if _, err := Judge(TrialRequest{
		HypothesisID:    "H_SPOOF_2",
		PreregSHA256:    strings.Repeat("b", 64),
		HoldoutSHA256:   strings.Repeat("d", 64),
		TrialLogPath:    spoofLogPath,
		Stream:          devStream,
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
		UnlockHoldout:   true,
		HoldoutStream:   holdStream,
	}); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
		t.Fatalf("ASTRA-R2-03: Shot 2 on identical HoldoutStream with spoofed distinct HoldoutSHA256 must fail with ErrHoldoutAlreadyUsed, got %v", err)
	}
}

func cloneStreamWithTweakedNonCausalMeta(s *timeline.Stream, receivedDeltaMicros timeline.UtcMicros, seqDelta uint64, prependFacts []timeline.Fact) *timeline.Stream {
	var facts []timeline.Fact
	facts = append(facts, prependFacts...)
	lastAv, ok := s.LastAvailable()
	if ok {
		cur := s.Cursor()
		endDT := timeline.NewDecisionTime(lastAv.Micros())
		for {
			cf, hasNext := cur.NextAt(endDT)
			if !hasNext {
				break
			}
			f := cf.Value()
			baseRecv := f.TS.Received.Micros()
			if baseRecv < f.TS.Available.Micros() {
				baseRecv = f.TS.Available.Micros()
			}
			f.TS.Received = timeline.NewReceivedTs(baseRecv + receivedDeltaMicros)
			f.Seq += seqDelta
			facts = append(facts, f)
		}
	}
	out, err := timeline.NewStream(facts)
	if err != nil {
		panic(err)
	}
	return out
}

func TestAstraR301ConcurrentSpoofedHoldoutSHAAndNonCausalMetadataSeal(t *testing.T) {
	devStream := buildSyntheticEdgeStream(2024)
	holdStream := buildSyntheticEdgeStream(2025)
	cfg := defaultCourtTestConfig()

	t.Run("T3_X1_concurrent_spoofed_holdout_sha_on_identical_holdout_stream", func(t *testing.T) {
		trialLogPath := filepath.Join(t.TempDir(), "t3_x1_trials.jsonl")
		const workers = 6
		start := make(chan struct{})
		var wg sync.WaitGroup
		var provenCount atomic.Int32
		var usedErrCount atomic.Int32

		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-start
				v, err := Judge(TrialRequest{
					HypothesisID:    fmt.Sprintf("H_T3_X1_%d", id),
					PreregSHA256:    fmt.Sprintf("%064x", 0x1000+id),
					HoldoutSHA256:   fmt.Sprintf("%064x", 0xaaaa0000+id),
					TrialLogPath:    trialLogPath,
					Stream:          devStream,
					StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
					Config:          cfg,
					UnlockHoldout:   true,
					HoldoutStream:   holdStream,
				})
				if err == nil {
					if v.Status == StatusProvenValid {
						provenCount.Add(1)
					} else {
						t.Errorf("worker %d expected PROVEN_VALID on winning unlock, got %s", id, v.Status)
					}
					return
				}
				if errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
					usedErrCount.Add(1)
					return
				}
				t.Errorf("worker %d unexpected error: %v", id, err)
			}(i)
		}
		close(start)
		wg.Wait()

		if provenCount.Load() != 1 || usedErrCount.Load() != workers-1 {
			t.Fatalf("T3-X1 expected 1 PROVEN_VALID and %d ErrHoldoutAlreadyUsed, got proven=%d usedErr=%d",
				workers-1, provenCount.Load(), usedErrCount.Load())
		}
		trials, err := forward.ReadTrials(trialLogPath)
		if err != nil {
			t.Fatal(err)
		}
		unlockedTrials := 0
		for _, tr := range trials {
			if tr.HoldoutUnlocked {
				unlockedTrials++
				if tr.HoldoutStreamSHA256 == "" {
					t.Fatalf("expected persisted HoldoutStreamSHA256 on unlocked trial: %+v", tr)
				}
			}
		}
		if unlockedTrials != 1 {
			t.Fatalf("T3-X1 expected unlockedTrials=1, got %d (%+v)", unlockedTrials, trials)
		}
	})

	t.Run("T3_X2_sequential_received_ts_seq_and_pre_holdout_padding_rejected", func(t *testing.T) {
		trialLogPath := filepath.Join(t.TempDir(), "t3_x2_trials.jsonl")
		shot1, err := Judge(TrialRequest{
			HypothesisID:    "H_T3_X2_SHOT1",
			PreregSHA256:    strings.Repeat("1", 64),
			HoldoutSHA256:   strings.Repeat("a", 64),
			TrialLogPath:    trialLogPath,
			Stream:          devStream,
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          cfg,
			UnlockHoldout:   true,
			HoldoutStream:   holdStream,
		})
		if err != nil || shot1.Status != StatusProvenValid {
			t.Fatalf("shot 1 expected PROVEN_VALID, got err=%v:\n%s", err, FormatVerdict(shot1))
		}

		tweakedHold := cloneStreamWithTweakedNonCausalMeta(holdStream, 1, 1000, nil)
		if canonicalStreamSHA256(tweakedHold) != canonicalStreamSHA256(holdStream) {
			t.Fatalf("T3-X2 canonicalStreamSHA256 must be invariant to +1us ReceivedTs and +1000 Seq renumbering")
		}

		if _, err := Judge(TrialRequest{
			HypothesisID:    "H_T3_X2_SHOT2_RECV_SEQ",
			PreregSHA256:    strings.Repeat("2", 64),
			HoldoutSHA256:   strings.Repeat("b", 64),
			TrialLogPath:    trialLogPath,
			Stream:          devStream,
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          cfg,
			UnlockHoldout:   true,
			HoldoutStream:   tweakedHold,
		}); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
			t.Fatalf("T3-X2 Shot 2 (+1us ReceivedTs + Seq shift) must fail with ErrHoldoutAlreadyUsed, got %v", err)
		}

		preDate := timeline.MakeDate(2024, time.December, 20)
		padFact := mkCourtBarFact(1, preDate, "005930", 50_000, 50_000, true)
		paddedHold := cloneStreamWithTweakedNonCausalMeta(holdStream, 5, 5000, []timeline.Fact{padFact})
		if canonicalStreamSHA256(engine.FilterHoldoutStream(paddedHold, cfg.HoldoutStart)) != canonicalStreamSHA256(holdStream) {
			t.Fatalf("T3-X2 filtered holdout digest must match holdStream regardless of pre-HoldoutStart padding")
		}

		if _, err := Judge(TrialRequest{
			HypothesisID:    "H_T3_X2_SHOT3_PRE_PADDING",
			PreregSHA256:    strings.Repeat("3", 64),
			HoldoutSHA256:   strings.Repeat("c", 64),
			TrialLogPath:    trialLogPath,
			Stream:          devStream,
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          cfg,
			UnlockHoldout:   true,
			HoldoutStream:   paddedHold,
		}); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
			t.Fatalf("T3-X2 Shot 3 (pre-HoldoutStart padding + ReceivedTs/Seq tweak) must fail with ErrHoldoutAlreadyUsed, got %v", err)
		}

		d := timeline.MakeDate(2025, time.January, 2)
		ts := timeline.Timestamps{
			Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
			Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
		}
		p1, _ := fixed.PriceFromInt(10_000)
		p2, _ := fixed.PriceFromInt(12_000)
		sA, err := timeline.NewStream([]timeline.Fact{{
			TS: ts, Seq: 1, Symbol: "005930", Kind: timeline.FactDisclosure,
			Payload: event.ParsedDisclosure{
				Family:      event.FamilyTender,
				RceptNo:     "20250102000001",
				StockCode:   "005930",
				ReportName:  "공개매수신고서",
				EventDate:   d,
				AvailableTs: ts.Available,
				Detail:      tender.OfferDoc{RceptNo: "20250102000001", StockCode: "005930", OfferPrice: p1, IsCash: true},
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
		sB, err := timeline.NewStream([]timeline.Fact{{
			TS: ts, Seq: 99, Symbol: "005930", Kind: timeline.FactDisclosure,
			Payload: event.ParsedDisclosure{
				Family:      event.FamilyTender,
				RceptNo:     "20250102000001",
				StockCode:   "005930",
				ReportName:  "공개매수신고서",
				EventDate:   d,
				AvailableTs: ts.Available,
				Detail:      tender.OfferDoc{RceptNo: "20250102000001", StockCode: "005930", OfferPrice: p2, IsCash: true},
			},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if canonicalStreamSHA256(sA) == canonicalStreamSHA256(sB) {
			t.Fatalf("causal ParsedDisclosure.Detail mutation must change canonicalStreamSHA256")
		}
	})
}

type astra2DelayUnverifiedStrat struct {
	step int
}

func (s *astra2DelayUnverifiedStrat) Name() string { return "astra2_delay_unverified" }

func (s *astra2DelayUnverifiedStrat) OnDecision(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
	s.step++
	d := ctx.Date()
	q, _ := fixed.QtyFromInt(10)
	if s.step == 1 {
		return []execution.OrderRequest{{
			ClientOrderID: "b1-" + d.Compact(), Symbol: "AAA", Market: instrument.MarketKRXKOSPI,
			Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q, Date: d,
		}}, nil
	}
	if s.step == 2 {
		return []execution.OrderRequest{{
			ClientOrderID: "s1-" + d.Compact(), Symbol: "AAA", Market: instrument.MarketKRXKOSPI,
			Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q, Date: d, ReduceOnly: true,
		}}, nil
	}
	if s.step == 3 {
		return []execution.OrderRequest{{
			ClientOrderID: "b2-" + d.Compact(), Symbol: "BBB", Market: instrument.MarketKRXKOSPI,
			Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q, Date: d,
		}}, nil
	}
	if s.step == 4 {
		return []execution.OrderRequest{{
			ClientOrderID: "s2-" + d.Compact(), Symbol: "BBB", Market: instrument.MarketKRXKOSPI,
			Side: ledger.SideSell, Type: execution.OrderMarket, Qty: q, Date: d, ReduceOnly: true,
		}}, nil
	}
	return nil, nil
}

func TestAstra2P3RefutesStressRunWithoutVerifiedMarkOrFills(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	d3 := timeline.MakeDate(2024, time.May, 7)
	d4 := timeline.MakeDate(2024, time.May, 8)
	d5 := timeline.MakeDate(2024, time.May, 9)
	d6 := timeline.MakeDate(2024, time.May, 10)
	dates := []timeline.Date{d1, d2, d3, d4, d5, d6}
	prices := []int64{10_000, 10_000, 12_000, 14_000, 16_000, 18_000}

	var facts []timeline.Fact
	seq := uint64(1)
	for i, d := range dates {
		ver := i < len(dates)-1
		facts = append(facts, mkCourtBarFact(seq, d, "AAA", prices[i], prices[i], ver))
		seq++
		facts = append(facts, mkCourtBarFact(seq, d, "BBB", prices[i], prices[i], ver))
		seq++
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	initCash, _ := fixed.CashFromInt(1_000_000)
	cfg := engine.RunConfig{
		Mode:          execution.ModeBacktest,
		InitialCash:   initCash,
		Costs:         instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI),
		FillDelayBars: 1,
		HoldoutStart:  timeline.MakeDate(2025, time.January, 1),
	}
	baseRes, err := engine.Run(stream, &astra2DelayUnverifiedStrat{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	p2 := judgeAccountingAndFills(baseRes)
	if !p2.Passed {
		t.Fatalf("expected base run to pass P2 (flat before unverified final bar), got %+v", p2)
	}
	p3, _ := judgeRealEdgeAndFragility(stream, func() engine.Strategy { return &astra2DelayUnverifiedStrat{} }, cfg, baseRes)
	if p3.Passed {
		t.Fatalf("expected P3 to refute when +1 bar delay run leaves unverified terminal mark, got %+v", p3)
	}
}

func TestWave2P1CatchesFundamentalAndSeriesLookaheadAndStopPriceDiff(t *testing.T) {
	d1 := timeline.MakeDate(2024, time.May, 2)
	d2 := timeline.MakeDate(2024, time.May, 3)
	d3 := timeline.MakeDate(2024, time.May, 7)
	av1 := timeline.NewAvailableTs(d1.KSTMarketCloseMicros())
	av3 := timeline.NewAvailableTs(d3.KSTMarketCloseMicros())
	q10, _ := fixed.QtyFromInt(10)
	sp1, _ := fixed.PriceFromInt(10_000)
	sp2, _ := fixed.PriceFromInt(10_100)

	if sameOrderRequestFields(
		execution.OrderRequest{ClientOrderID: "x", Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderStop, Qty: q10, StopPrice: sp1},
		execution.OrderRequest{ClientOrderID: "x", Symbol: "005930", Side: ledger.SideBuy, Type: execution.OrderStop, Qty: q10, StopPrice: sp2},
	) {
		t.Fatalf("sameOrderRequestFields must detect StopPrice difference")
	}

	initCash, _ := fixed.CashFromInt(1_000_000)
	cfg := engine.RunConfig{
		Mode: execution.ModeBacktest, InitialCash: initCash,
		Costs: instrument.DefaultKRXSchedule(instrument.MarketKRXKOSPI), FillDelayBars: 1,
		HoldoutStart: timeline.MakeDate(2025, time.January, 1),
	}

	fundStream, err := timeline.NewStream([]timeline.Fact{
		mkCourtBarFact(1, d1, "005930", 10_000, 10_000, true),
		mkCourtBarFact(2, d2, "005930", 10_000, 10_000, true),
		mkCourtBarFact(3, d3, "005930", 10_000, 10_000, true),
		{
			TS: timeline.Timestamps{Event: timeline.NewEventTs(d1.KSTMarketCloseMicros()), Available: av1}, Seq: 4, Symbol: "005930", Kind: timeline.FactFundamental,
			Payload: pit.FundamentalRecord{Symbol: "005930", Metric: "OP", PeriodEnd: d1, ReportCode: "11011", FilingID: "20240502000001", Unit: pit.UnitKRW, Value: 100, AvailableTs: av1},
		},
		{
			TS: timeline.Timestamps{Event: timeline.NewEventTs(d3.KSTMarketCloseMicros()), Available: av3}, Seq: 5, Symbol: "005930", Kind: timeline.FactFundamental,
			Payload: pit.FundamentalRecord{Symbol: "005930", Metric: "OP", PeriodEnd: d3, ReportCode: "11011", FilingID: "20240507000002", Unit: pit.UnitKRW, Value: 500, AvailableTs: av3},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mutFund, err := fundStream.MutateFuture(mutateFutureFact).After(timeline.NewDecisionTime(av1.Micros()))
	if err != nil {
		t.Fatal(err)
	}
	if canonicalStreamSHA256(fundStream) == canonicalStreamSHA256(mutFund) {
		t.Fatalf("MutateFuture on FactFundamental must change canonicalStreamSHA256")
	}

	var sawFutureFund atomic.Bool
	peekFundFactory := func() engine.Strategy {
		return &funcTestStrat{
			name: "peek_fund",
			fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
				if rec, ok := ctx.LatestFundamental("005930", "OP"); ok && rec.Value == 500 {
					sawFutureFund.Store(true)
				}
				if ctx.Date() == d1 && sawFutureFund.Load() {
					return []execution.OrderRequest{{ClientOrderID: "pf1", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10}}, nil
				}
				return nil, nil
			},
		}
	}
	vFund, err := Judge(TrialRequest{HypothesisID: "h_fund_peek", PreregSHA256: "sha_fp", CumulativeTrialsM: 1, Stream: fundStream, Config: cfg, StrategyFactory: peekFundFactory})
	if err != nil {
		t.Fatal(err)
	}
	if vFund.Propositions[0].Passed || vFund.Status != StatusRefuted {
		t.Fatalf("expected P1 to catch FactFundamental peek:\n%s", FormatVerdict(vFund))
	}

	causalFundFactory := func() engine.Strategy {
		return &funcTestStrat{
			name: "causal_fund",
			fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
				if rec, ok := ctx.LatestFundamental("005930", "OP"); ok && rec.Value > 0 && ctx.Date() == d1 {
					return []execution.OrderRequest{{ClientOrderID: "cf1", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10}}, nil
				}
				return nil, nil
			},
		}
	}
	baseCausal, err := engine.Run(fundStream, causalFundFactory(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if p1 := judgeCausality(fundStream, causalFundFactory, cfg, baseCausal); !p1.Passed {
		t.Fatalf("causal fundamental strategy must pass P1: %+v", p1)
	}

	seriesStream, err := timeline.NewStream([]timeline.Fact{
		mkCourtBarFact(1, d1, "005930", 10_000, 10_000, true),
		mkCourtBarFact(2, d2, "005930", 10_000, 10_000, true),
		mkCourtBarFact(3, d3, "005930", 10_000, 10_000, true),
		{
			TS: timeline.Timestamps{Event: timeline.NewEventTs(d1.KSTMarketCloseMicros()), Available: av1}, Seq: 4, Symbol: "", Kind: timeline.FactSeries,
			Payload: pit.SeriesRecord{Date: d1, Series: "USDKRW", Symbol: "", Unit: pit.UnitIndex, Value: 1350, ScaleExp: 0, RevisionID: "r1", AvailableTs: av1},
		},
		{
			TS: timeline.Timestamps{Event: timeline.NewEventTs(d3.KSTMarketCloseMicros()), Available: av3}, Seq: 5, Symbol: "", Kind: timeline.FactSeries,
			Payload: pit.SeriesRecord{Date: d3, Series: "USDKRW", Symbol: "", Unit: pit.UnitIndex, Value: 1400, ScaleExp: 0, RevisionID: "r1", AvailableTs: av3},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	mutSeries, err := seriesStream.MutateFuture(mutateFutureFact).After(timeline.NewDecisionTime(av1.Micros()))
	if err != nil {
		t.Fatal(err)
	}
	if canonicalStreamSHA256(seriesStream) == canonicalStreamSHA256(mutSeries) {
		t.Fatalf("MutateFuture on FactSeries must change canonicalStreamSHA256")
	}

	var sawFutureSeries atomic.Bool
	peekSeriesFactory := func() engine.Strategy {
		return &funcTestStrat{
			name: "peek_series",
			fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
				if rec, ok := ctx.LatestSeries("USDKRW", ""); ok && rec.Value == 1400 {
					sawFutureSeries.Store(true)
				}
				if ctx.Date() == d1 && sawFutureSeries.Load() {
					return []execution.OrderRequest{{ClientOrderID: "ps1", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10}}, nil
				}
				return nil, nil
			},
		}
	}
	vSeries, err := Judge(TrialRequest{HypothesisID: "h_series_peek", PreregSHA256: "sha_sp", CumulativeTrialsM: 1, Stream: seriesStream, Config: cfg, StrategyFactory: peekSeriesFactory})
	if err != nil {
		t.Fatal(err)
	}
	if vSeries.Propositions[0].Passed || vSeries.Status != StatusRefuted {
		t.Fatalf("expected P1 to catch FactSeries peek:\n%s", FormatVerdict(vSeries))
	}

	causalSeriesFactory := func() engine.Strategy {
		return &funcTestStrat{
			name: "causal_series",
			fn: func(ctx *engine.CausalContext) ([]execution.OrderRequest, error) {
				if rec, ok := ctx.LatestSeries("USDKRW", ""); ok && rec.Value > 1300 && ctx.Date() == d1 {
					return []execution.OrderRequest{{ClientOrderID: "cs1", Symbol: "005930", Market: instrument.MarketKRXKOSPI, Side: ledger.SideBuy, Type: execution.OrderMarket, Qty: q10}}, nil
				}
				return nil, nil
			},
		}
	}
	baseSeries, err := engine.Run(seriesStream, causalSeriesFactory(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if p1 := judgeCausality(seriesStream, causalSeriesFactory, cfg, baseSeries); !p1.Passed {
		t.Fatalf("causal series strategy must pass P1: %+v", p1)
	}

	holdStart := timeline.MakeDate(2025, time.January, 1)
	holdAv := timeline.NewAvailableTs(timeline.MakeDate(2025, time.March, 15).KSTMarketCloseMicros())
	fy24End := timeline.MakeDate(2024, time.December, 31)
	holdLagStream, err := timeline.NewStream([]timeline.Fact{{
		TS: timeline.Timestamps{Event: timeline.NewEventTs(fy24End.KSTMarketCloseMicros()), Available: holdAv}, Seq: 1, Symbol: "005930", Kind: timeline.FactFundamental,
		Payload: pit.FundamentalRecord{Symbol: "005930", Metric: "REVENUE", PeriodEnd: fy24End, ReportCode: "11011", FilingID: "20250315000001", Unit: pit.UnitKRW, Value: 300_000_000_000_000, AvailableTs: holdAv},
	}})
	if err != nil {
		t.Fatal(err)
	}
	reqOK := TrialRequest{
		Config:        engine.RunConfig{HoldoutStart: holdStart},
		PreregSHA256:  "abc",
		HypothesisID:  "h1",
		HoldoutStream: holdLagStream,
	}
	if pre := prevalidateHoldout(reqOK, fundStream); !pre.ok {
		t.Fatalf("lagging FY2024 fundamental filed in holdout should pass prevalidateHoldout: %+v", pre)
	}
	devDupStream, err := timeline.NewStream([]timeline.Fact{{
		TS: timeline.Timestamps{Event: timeline.NewEventTs(d1.KSTMarketCloseMicros()), Available: av1}, Seq: 1, Symbol: "005930", Kind: timeline.FactFundamental,
		Payload: pit.FundamentalRecord{Symbol: "005930", Metric: "REVENUE", PeriodEnd: d1, ReportCode: "11011", FilingID: "20250315000001", Unit: pit.UnitKRW, Value: 1, AvailableTs: av1},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if pre := prevalidateHoldout(reqOK, devDupStream); pre.ok {
		t.Fatalf("overlapping FundamentalRecord.FilingID across dev/holdout must fail prevalidateHoldout")
	}
}
