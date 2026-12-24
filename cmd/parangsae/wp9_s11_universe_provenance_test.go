package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 40)
	filed := dates[25]
	offer := tender.OfferDoc{
		RceptNo: "20240207000001", RceptDate: filed, StockCode: "035420",
		OfferPrice: wp9Px(60_000), StartDate: filed, EndDate: dates[35],
		IsCash: true, Condition: tender.ConditionUnconditionalFull,
	}
	for _, name := range []string{"residual_mom", "long_short_pair", "flow_smart_money"} {
		t.Run(name, func(t *testing.T) {
			var bars, filings wp9Facts
			wp9CrossSectionBars(&bars, dates)
			wp9CrossSectionBars(&filings, dates)
			filings.disclosure(filed.KSTMarketCloseMicros(), "035420", offer.RceptNo, "", offer)
			for where, streams := range map[string]courtStreams{
				"--stream":         {dev: filings.stream(t)},
				"--holdout-stream": {dev: bars.stream(t), holdout: filings.stream(t)},
			} {
				err := refuseUnsuitableStreams(name, streams)
				if !errors.Is(err, errEventSelectedUniverse) || !strings.Contains(err.Error(), where+" carries a filing for 035420") {
					t.Fatalf("%s ranks every bar symbol in the stream; %s carrying filings was assembled around events and must be refused, got %v", name, where, err)
				}
			}
			if err := refuseUnsuitableStreams(name, courtStreams{dev: bars.stream(t), holdout: bars.stream(t)}); err != nil {
				t.Fatalf("%s must accept bars-only streams, got %v", name, err)
			}
			if err := refuseUnsuitableStreams("tender", courtStreams{dev: filings.stream(t)}); err != nil {
				t.Fatalf("an event strategy needs filings, got %v", err)
			}
		})
	}
}

func wp9WriteBarsOnlyStream(t *testing.T, path string, year int) {
	t.Helper()
	var bars []streamjsonl.Record
	for _, rec := range buildCLITenderRecords(year, 3) {
		if rec.Kind == "bar" {
			bars = append(bars, rec)
		}
	}
	if err := WriteStreamJSONL(path, bars); err != nil {
		t.Fatal(err)
	}
}

func TestWP9CourtRefusesEventSelectedStreamBeforeRecordingATrial(t *testing.T) {
	for _, name := range []string{"residual_mom", "long_short_pair", "flow_smart_money"} {
		t.Run(name, func(t *testing.T) {
			f := wp6NewCourtFixture(t)
			receipt := filepath.Join(f.dir, "receipt.json")
			if rc := f.court("H_WP9_EVENT_SELECTED", "--strategy="+name, "--receipt-out="+receipt); rc != 2 {
				t.Errorf("%s on a dev stream that carries filings must exit 2, got %d", name, rc)
			}
			wp6AssertAbsent(t, f.canonical)
			wp6AssertAbsent(t, receipt)

			wp9WriteBarsOnlyStream(t, f.dev, 2024)
			if rc := f.court("H_WP9_EVENT_SELECTED", "--strategy="+name, "--holdout-stream="+f.hold, "--receipt-out="+receipt); rc != 2 {
				t.Errorf("%s on a holdout stream that carries filings must exit 2 even while the holdout stays sealed, got %d", name, rc)
			}
			wp6AssertAbsent(t, f.canonical)
			wp6AssertAbsent(t, receipt)

			wp9WriteBarsOnlyStream(t, f.hold, 2025)
			if rc := f.court("H_WP9_LIST_BUILT", "--strategy="+name, "--holdout-stream="+f.hold, "--receipt-out="+receipt); rc == 2 {
				t.Errorf("%s on bars-only streams must be judged, got exit 2", name)
			}
			rows, err := forward.ReadTrials(f.canonical)
			if err != nil || len(rows) != 1 || rows[0].HypothesisID != "H_WP9_LIST_BUILT" {
				t.Fatalf("only the judged run may count as a trial: rows=%+v err=%v", rows, err)
			}
		})
	}
}

func TestWP9ResidualMomStillRunsOnListBuiltStream(t *testing.T) {
	t.Parallel()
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
