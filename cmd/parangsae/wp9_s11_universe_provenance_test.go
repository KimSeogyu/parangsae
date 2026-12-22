package main

import (
	"errors"
	"testing"
	"time"

	"parangsae/internal/court"
	"parangsae/internal/engine"
	"parangsae/internal/event/tender"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

func wp9CrossSectionBars(w *wp9Facts, dates []timeline.Date) {
	syms := []string{"005930", "000660", "035420", "068270"}
	for k, sym := range syms {
		prev := int64(50_000)
		for i, d := range dates {
			cur := prev + int64((k-1)*200+(i%3)*100)
			w.bar(d, sym, instrument.MarketKRXKOSPI, prev, cur, prev, true)
			prev = cur
		}
	}
}

func TestWP9CrossSectionalStrategiesRefuseEventSelectedStream(t *testing.T) {
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 40)
	filed := dates[25]
	offer := tender.OfferDoc{
		RceptNo: "20240207000001", RceptDate: filed, StockCode: "035420",
		OfferPrice: wp9Px(60_000), StartDate: filed, EndDate: dates[35],
		IsCash: true, Condition: tender.ConditionUnconditionalFull,
	}
	for _, name := range []string{"residual_mom", "long_short_pair", "flow_smart_money"} {
		t.Run(name, func(t *testing.T) {
			var w wp9Facts
			wp9CrossSectionBars(&w, dates)
			w.disclosure(filed.KSTMarketCloseMicros(), "035420", offer.RceptNo, "", offer)
			factory, err := resolveStrategyFactory(name)
			if err != nil {
				t.Fatal(err)
			}
			_, err = engine.Run(w.stream(t), factory(), wp9CourtConfig(instrument.MarketKRXKOSPI))
			if !errors.Is(err, errEventSelectedUniverse) {
				t.Fatalf("%s ranks every bar symbol in the stream; a stream carrying filings was assembled around events and must be refused, got %v", name, err)
			}
		})
	}
}

func TestWP9CourtRefusesResidualMomOnEventSelectedStream(t *testing.T) {
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 40)
	filed := dates[25]
	var w wp9Facts
	wp9CrossSectionBars(&w, dates)
	w.disclosure(filed.KSTMarketCloseMicros(), "035420", "20240207000001", "", tender.OfferDoc{
		RceptNo: "20240207000001", RceptDate: filed, StockCode: "035420",
		OfferPrice: wp9Px(60_000), StartDate: filed, EndDate: dates[35],
		IsCash: true, Condition: tender.ConditionUnconditionalFull,
	})
	factory, err := resolveStrategyFactory("residual_mom")
	if err != nil {
		t.Fatal(err)
	}
	v, err := court.Judge(court.TrialRequest{
		HypothesisID: "wp9_s11_residual_mom", PreregSHA256: "sha_wp9_s11", CumulativeTrialsM: 1,
		Stream: w.stream(t), StrategyFactory: factory, Config: wp9CourtConfig(instrument.MarketKRXKOSPI),
	})
	if !errors.Is(err, errEventSelectedUniverse) {
		t.Fatalf("court must refuse residual_mom on an event-selected stream instead of judging it, got verdict=%+v err=%v", v, err)
	}
}

func TestWP9ResidualMomStillRunsOnListBuiltStream(t *testing.T) {
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 40)
	var w wp9Facts
	wp9CrossSectionBars(&w, dates)
	factory, err := resolveStrategyFactory("residual_mom")
	if err != nil {
		t.Fatal(err)
	}
	res, err := engine.Run(w.stream(t), factory(), wp9CourtConfig(instrument.MarketKRXKOSPI))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Fills) == 0 {
		t.Fatalf("residual_mom produced no fills on a bars-only stream")
	}
}
