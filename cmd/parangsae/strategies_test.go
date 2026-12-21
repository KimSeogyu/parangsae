package main

import (
	"math/big"
	"testing"
	"time"

	"parangsae/internal/court"
	"parangsae/internal/engine"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

func TestWave3IntegerMathHelpers(t *testing.T) {
	if got := isqrtBig(big.NewInt(0)); got != 0 {
		t.Fatalf("isqrtBig(0) = %d", got)
	}
	if got := isqrtBig(big.NewInt(144)); got != 12 {
		t.Fatalf("isqrtBig(144) = %d", got)
	}
	p1, _ := fixed.PriceFromInt(10_000)
	p2, _ := fixed.PriceFromInt(10_500)
	if r, ok := clampedReturnBps(p2, p1); !ok || r != 500 {
		t.Fatalf("clampedReturnBps(10500,10000) = (%d,%v)", r, ok)
	}
	pTiny, _ := fixed.NewPrice(1)
	pHuge, _ := fixed.PriceFromInt(1_000_000)
	if r, ok := clampedReturnBps(pHuge, pTiny); !ok || r != maxAbsReturnBps {
		t.Fatalf("expected clamp to %d, got (%d,%v)", maxAbsReturnBps, r, ok)
	}
	if v, ok := rescaleMetricToExp(1455, 0, -2); !ok || v != 145500 {
		t.Fatalf("rescaleMetricToExp(1455,0,-2) = (%d,%v)", v, ok)
	}
	if v, ok := rescaleMetricToExp(14550, -1, -2); !ok || v != 145500 {
		t.Fatalf("rescaleMetricToExp(14550,-1,-2) = (%d,%v)", v, ok)
	}
	if v, ok := rescaleMetricToExp(145512, -2, 0); !ok || v != 1455 {
		t.Fatalf("rescaleMetricToExp(145512,-2,0) = (%d,%v)", v, ok)
	}
}

func makeWave3ETFStream(t *testing.T, n int) *timeline.Stream {
	t.Helper()
	d := timeline.MakeDate(2024, time.January, 2)
	var facts []timeline.Fact
	seq := uint64(1)
	prevA, prevB := int64(30_000), int64(50_000)
	for i := 0; i < n; i++ {
		if i > 0 {
			d = instrument.AddKRXTradingDays(d, 1)
		}
		curA := prevA + 150
		if i%5 == 2 {
			curA = prevA - 50
		}
		curB := prevB + 50
		if i%4 == 1 {
			curB = prevB - 20
		}
		ts := d.KSTMarketCloseMicros()
		mk := func(sym string, cur, prev int64) timeline.Fact {
			pC, _ := fixed.PriceFromInt(cur)
			pP, _ := fixed.PriceFromInt(prev)
			lo := min(cur, prev) - 50
			hi := max(cur, prev) + 50
			pL, _ := fixed.PriceFromInt(lo)
			pH, _ := fixed.PriceFromInt(hi)
			vol, _ := fixed.QtyFromInt(100_000)
			f := timeline.Fact{
				TS:     timeline.Timestamps{Event: timeline.NewEventTs(ts), Available: timeline.NewAvailableTs(ts)},
				Seq:    seq,
				Symbol: sym,
				Kind:   timeline.FactBar,
				Payload: pit.MarketBar{
					Date: d, Symbol: sym, Market: instrument.MarketKRXETF,
					RawOpen: pP, RawHigh: pH, RawLow: pL, RawClose: pC, PrevClose: pP,
					Volume: vol, VerifiedRaw: true,
				},
			}
			seq++
			return f
		}
		facts = append(facts, mk("069500", curA, prevA))
		facts = append(facts, mk("148070", curB, prevB))
		vkVal := int64(1800)
		fxVal := int64(133000)
		if i >= n/2 {
			vkVal = 2900
			fxVal = 147000
		}
		facts = append(facts, timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(ts), Available: timeline.NewAvailableTs(ts)},
			Seq:    seq,
			Symbol: "",
			Kind:   timeline.FactSeries,
			Payload: pit.SeriesRecord{
				Date: d, Series: "VKOSPI", Symbol: "", Unit: pit.UnitIndex,
				Value: vkVal, ScaleExp: -2, RevisionID: "eod", AvailableTs: timeline.NewAvailableTs(ts),
			},
		})
		seq++
		facts = append(facts, timeline.Fact{
			TS:     timeline.Timestamps{Event: timeline.NewEventTs(ts), Available: timeline.NewAvailableTs(ts)},
			Seq:    seq,
			Symbol: "",
			Kind:   timeline.FactSeries,
			Payload: pit.SeriesRecord{
				Date: d, Series: "USDKRW", Symbol: "", Unit: pit.UnitIndex,
				Value: fxVal, ScaleExp: -2, RevisionID: "eod", AvailableTs: timeline.NewAvailableTs(ts),
			},
		})
		seq++
		prevA, prevB = curA, curB
	}
	stream, err := timeline.NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func TestWave3AllStrategiesPassP1AndP2WithETFZeroSellTax(t *testing.T) {
	stream := makeWave3ETFStream(t, 40)
	initCash, _ := fixed.CashFromInt(50_000_000)
	cfg := engine.RunConfig{
		Mode:            execution.ModeBacktest,
		InitialCash:     initCash,
		Costs:           instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
		IdleCashRateBps: fixed.NewBps(300),
		FillDelayBars:   1,
		HoldoutStart:    timeline.MakeDate(2025, time.January, 1),
	}
	names := []string{"etf_cta", "etf_risk_parity", "regime_switch", "residual_mom"}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			factory, err := resolveStrategyFactory(name)
			if err != nil {
				t.Fatal(err)
			}
			v, err := court.Judge(court.TrialRequest{
				HypothesisID:      "wave3_" + name,
				PreregSHA256:      "sha_w3_" + name,
				CumulativeTrialsM: 1,
				Stream:            stream,
				StrategyFactory:   factory,
				Config:            cfg,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !v.Propositions[0].Passed {
				t.Fatalf("%s failed P1:\n%s", name, court.FormatVerdict(v))
			}
			if !v.Propositions[1].Passed {
				t.Fatalf("%s failed P2:\n%s", name, court.FormatVerdict(v))
			}
			res, err := engine.Run(stream, factory(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Fills) == 0 {
				t.Fatalf("%s produced zero fills", name)
			}
			for _, f := range res.Fills {
				if f.Tax.Ticks() != 0 {
					t.Fatalf("%s ETF fill had non-zero tax: %+v", name, f)
				}
			}
		})
	}
}
