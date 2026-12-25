package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp9CrossSectionBars(w *wp9Facts, dates []timeline.Date) {
	syms := []string{"005930", "000660", "035420", "068270"}
	for k, sym := range syms {
		prev := int64(50_000)
		for i, d := range dates {
			cur := prev + int64((k-1)*200+(i%3)*100)
			w.bar(d, sym, spec.MarketEquity, prev, cur, prev, true)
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
			desc, ok := lookupStrategyByCLIKey(name)
			if !ok {
				t.Fatalf("unknown strategy %q", name)
			}
			var bars, filings wp9Facts
			wp9CrossSectionBars(&bars, dates)
			wp9CrossSectionBars(&filings, dates)
			filings.disclosure(int64(filed.KSTMarketCloseMicros()), "035420", offer.RceptNo, "", offer)
			barsMeta, _ := bars.memoryFactory()
			filingsMeta, _ := filings.memoryFactory()
			for where, pair := range map[string]struct {
				dev  forward.ManifestMeta
				hold *forward.ManifestMeta
			}{
				"--dev-manifest":     {dev: filingsMeta},
				"--holdout-manifest": {dev: barsMeta, hold: &filingsMeta},
			} {
				err := refuseUnsuitableManifest(desc, pair.dev, pair.hold)
				if !errors.Is(err, errEventSelectedManifest) || !strings.Contains(err.Error(), where+" carries disclosures") {
					t.Fatalf("%s ranks every bar symbol; %s carrying disclosures must be refused, got %v", name, where, err)
				}
			}
			if err := refuseUnsuitableManifest(desc, barsMeta, &barsMeta); err != nil {
				t.Fatalf("%s must accept bars-only manifests, got %v", name, err)
			}
			tenderDesc, _ := lookupStrategyByCLIKey("tender")
			if err := refuseUnsuitableManifest(tenderDesc, filingsMeta, nil); err != nil {
				t.Fatalf("an event strategy needs filings, got %v", err)
			}
		})
	}
}

func wp9WriteBarsOnlyManifest(t *testing.T, manifestPath, split string, year int) string {
	t.Helper()
	dates := wp9Sessions(timeline.MakeDate(year, time.January, 2), 40)
	var w wp9Facts
	wp9CrossSectionBars(&w, dates)
	return w.parquetManifest(t, filepath.Dir(manifestPath), manifestPath, split, spec.AssetKRXEquity)
}

func TestWP9CourtRefusesEventSelectedStreamBeforeRecordingATrial(t *testing.T) {
	specDir, err := filepath.Abs("../../spec/markets")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"residual_mom", "long_short_pair", "flow_smart_money"} {
		t.Run(name, func(t *testing.T) {
			f := wp6NewCourtFixture(t)
			receipt := filepath.Join(f.dir, "receipt.json")
			if rc := f.court("H_WP9_EVENT_SELECTED", "--strategy="+name, "--spec-dir="+specDir, "--receipt-out="+receipt); rc != 2 {
				t.Errorf("%s on a dev manifest carrying filings must exit 2, got %d", name, rc)
			}
			wp6AssertAbsent(t, f.canonical)
			wp6AssertAbsent(t, receipt)

			devBars := wp9WriteBarsOnlyManifest(t, filepath.Join(f.dir, "dev_bars", "manifest.json"), "dev", 2024)
			argsHold := []string{
				"court", "--strategy=" + name, "--asset-class=KRX_EQUITY", "--spec-dir=" + specDir,
				"--dev-manifest=" + devBars, "--holdout-manifest=" + f.hold,
				"--initial-capital=KRW:100000000", "--reporting-currency=KRW",
				"--hypothesis=H_WP9_EVENT_SELECTED", "--prereg=" + f.prereg, "--receipt-out=" + receipt,
			}
			if rc := runCourtCLIWithEnv(argsHold[1:], f.env); rc != 2 {
				t.Errorf("%s on a holdout manifest carrying filings must exit 2, got %d", name, rc)
			}
			wp6AssertAbsent(t, f.canonical)
			wp6AssertAbsent(t, receipt)

			if err := os.WriteFile(f.canonical, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			holdBars := wp9WriteBarsOnlyManifest(t, filepath.Join(f.dir, "hold_bars", "manifest.json"), "holdout", 2025)
			argsValid := []string{
				"court", "--strategy=" + name, "--asset-class=KRX_EQUITY", "--spec-dir=" + specDir,
				"--dev-manifest=" + devBars, "--holdout-manifest=" + holdBars,
				"--initial-capital=KRW:100000000", "--reporting-currency=KRW",
				"--hypothesis=H_WP9_LIST_BUILT", "--prereg=" + f.prereg, "--receipt-out=" + receipt,
			}
			if rc := runCourtCLIWithEnv(argsValid[1:], f.env); rc == 2 {
				t.Errorf("%s on bars-only manifests must be judged, got exit 2", name)
			}
			tlog, err := forward.ReadTrialLog(f.canonical)
			if err != nil || len(tlog.TrialsV2) != 1 || tlog.TrialsV2[0].HypothesisID != "H_WP9_LIST_BUILT" {
				t.Fatalf("only the judged run may count as a trial: rows=%+v err=%v", tlog.TrialsV2, err)
			}
		})
	}
}

func TestWP9ResidualMomStillRunsOnListBuiltStream(t *testing.T) {
	t.Parallel()
	dates := wp9Sessions(timeline.MakeDate(2024, time.January, 2), 40)
	var w wp9Facts
	wp9CrossSectionBars(&w, dates)
	desc, ok := lookupStrategyByCLIKey("residual_mom")
	if !ok {
		t.Fatal("unknown strategy residual_mom")
	}
	res, _ := wp9Run(t, &w, desc.Factory())
	if res.FillCount == 0 {
		t.Fatalf("residual_mom produced no fills on a bars-only stream")
	}
}
