package main

import (
	"context"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func pathsUnder(t *testing.T, dir string) []string {
	t.Helper()
	var paths []string
	if err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		paths = append(paths, p)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return paths
}

func TestCourtRefusesAHopelessRequestBeforeItCountsATrial(t *testing.T) {
	f := wp6NewCourtFixture(t)
	etf := buildWave1CETFManifest(t, filepath.Join(f.dir, "etf_ds"))
	notADir := filepath.Join(f.prereg, "out")
	fresh := filepath.Join(f.dir, "new", "deep")
	for name, extra := range map[string][]string{
		"negative participation":               {"--max-participation-bps=-1"},
		"above 10000 participation":            {"--max-participation-bps=10001"},
		"negative cash":                        {"--initial-capital=KRW:-5"},
		"no cash":                              {"--initial-capital=KRW:0"},
		"receipt is a directory":               {"--receipt-out=" + t.TempDir()},
		"receipt below a file":                 {"--receipt-out=" + notADir},
		"dev report is a directory":            {"--family-trials=3", "--dev-report-out=" + t.TempDir()},
		"dev report below a file":              {"--family-trials=3", "--dev-report-out=" + notADir},
		"tearsheet is a directory":             {"--report-html=" + t.TempDir()},
		"tearsheet below a file":               {"--report-html=" + notADir},
		"good receipt with a bad tearsheet":    {"--receipt-out=" + filepath.Join(fresh, "r.json"), "--report-html=" + t.TempDir()},
		"receipt below the tearsheet":          {"--receipt-out=" + filepath.Join(fresh, "r.json"), "--report-html=" + fresh},
		"tearsheet below the receipt":          {"--receipt-out=" + fresh, "--report-html=" + filepath.Join(fresh, "r.html")},
		"receipt below the trial log":          {"--receipt-out=" + filepath.Join(f.dir, "scratch.jsonl", "r.json"), "--scratch-trial-log=" + filepath.Join(f.dir, "scratch.jsonl")},
		"no cash with a scratch log to create": {"--initial-capital=KRW:0", "--scratch-trial-log=" + filepath.Join(fresh, "scratch.jsonl")},
		"dollar account for won stocks":        {"--initial-capital=US:default:USD:100000", "--reporting-currency=USD"},
		"perpetual account for won stocks":     {"--initial-capital=BINANCE:default:USDT:100000", "--reporting-currency=USDT"},
		"benchmark without a price":            {"--track=beta_audit", "--benchmark=KRX:etf:069500"},
		"pinned universe absent from stream":   {"--strategy=etf_equal_weight"},
		"regime series absent from stream":     {"--strategy=regime_switch", "--dev-manifest=" + etf},
		"holdout file as the dev manifest":     {"--dev-manifest=" + f.hold},
		"holdout and dev swapped":              {"--dev-manifest=" + f.hold, "--holdout-manifest=" + f.dev},
		"holdout file for an ETF strategy":     {"--strategy=etf_cta", "--dev-manifest=" + f.hold},
		"holdout file for a pinned universe":   {"--strategy=etf_equal_weight", "--dev-manifest=" + f.hold},
		"holdout file for an audit":            {"--track=beta_audit", "--dev-manifest=" + f.hold},
		"bar holdout with other symbols":       {"--strategy=etf_cta", "--dev-manifest=" + etf, "--holdout-manifest=" + f.hold, "--holdout-start=2025-01-01", "--holdout-end=2025-12-31"},
	} {
		t.Run(name, func(t *testing.T) {
			before := pathsUnder(t, f.dir)
			if rc := f.court("H_HOPELESS", extra...); rc != 2 {
				t.Errorf("exit=%d, want 2", rc)
			}
			if after := pathsUnder(t, f.dir); !slices.Equal(before, after) {
				t.Errorf("a refused run left files behind: %v", after)
			}
		})
	}
	if rc := f.court("H_AFTER_THE_TYPOS", "--receipt-out="+filepath.Join(fresh, "r.json")); rc != 3 {
		t.Fatalf("corrected run exit=%d, want 3", rc)
	}
	tlog, err := forward.ReadTrialLog(f.canonical)
	if err != nil || len(tlog.TrialsV2) != 1 {
		t.Fatalf("only the corrected run may count, got %d rows err=%v", len(tlog.TrialsV2), err)
	}
}

func writeOtherCompaniesHoldout(t *testing.T, dir string, withFilings bool, board spec.Board) string {
	t.Helper()
	interner := spec.NewMutableInternerFrom(nil)
	facts := buildCLITenderFacts(t, interner, 2025, 3)
	outInterner := spec.NewMutableInternerFrom(nil)
	var outFacts []timeline.Fact
	for _, f := range facts {
		if !withFilings && f.Kind != timeline.FactBar {
			continue
		}
		origID, ok := interner.InstrumentByKey(f.InstrumentKey)
		if !ok {
			continue
		}
		mt := spec.MarketEquity
		if board == spec.BoardETF {
			mt = spec.MarketETF
		}
		newID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: mt, NativeSymbol: "9" + origID.NativeSymbol[1:]}
		newKey := outInterner.Intern(newID, board)
		switch f.Kind {
		case timeline.FactBar:
			b, _ := f.Bar()
			b.Symbol = newID.NativeSymbol
			f = timeline.NewBarFact(f.TS, newKey, b)
		case timeline.FactDisclosure:
			dm, _ := f.DisclosureMeta()
			rawJSON, _ := f.DisclosureJSON()
			det, err := codec.DecodeDisclosure(dm, rawJSON)
			if err != nil {
				t.Fatal(err)
			}
			if od, ok := det.(tender.OfferDoc); ok {
				od.StockCode = newID.NativeSymbol
				subKind, encJSON, err := codec.EncodeDisclosure(od)
				if err != nil {
					t.Fatal(err)
				}
				dm.SubKind = subKind
				f = timeline.NewDisclosureFact(f.TS, newKey, dm, encJSON)
			} else {
				f.InstrumentKey = newKey
			}
		default:
			f.InstrumentKey = newKey
		}
		outFacts = append(outFacts, f)
	}
	return wp5WriteParquetManifest(t, dir, "holdout", spec.AssetKRXEquity, "1d", "2025-01-01", "2025-12-31", outInterner, outFacts)
}

func TestCourtRefusesAFilingStrategyOnOtherCompaniesThatNeverFile(t *testing.T) {
	f := wp6NewCourtFixture(t)
	stockHold := writeOtherCompaniesHoldout(t, filepath.Join(f.dir, "hold_other_stocks"), false, spec.BoardKOSPI)
	etfHold := writeOtherCompaniesHoldout(t, filepath.Join(f.dir, "hold_other_etfs"), false, spec.BoardETF)
	for name, hold := range map[string]string{"stocks": stockHold, "ETFs": etfHold} {
		for _, entry := range strategyRegistryEntries {
			if !entry.SelectsByFilings {
				continue
			}
			for _, unlock := range []string{"false", "true"} {
				rc := f.court("H_NO_FILER", "--strategy="+entry.CLIKey, "--holdout-manifest="+hold, "--holdout-start=2025-01-01", "--holdout-end=2025-12-31", "--unlock-holdout="+unlock, "--receipt-out="+filepath.Join(f.dir, "r.json"))
				if rc != 2 {
					t.Errorf("%s on %s without a filing, unlock=%s: exit=%d, want 2", entry.CLIKey, name, unlock, rc)
				}
			}
		}
	}
	tlog, err := forward.ReadTrialLog(f.canonical)
	if err != nil || len(tlog.TrialsV2) != 0 {
		t.Fatalf("a refused holdout must not count a trial, got %d rows err=%v", len(tlog.TrialsV2), err)
	}
}

func TestCourtJudgesAFilingStrategyOnCompaniesThatFileOnlyInTheHoldout(t *testing.T) {
	f := wp6NewCourtFixture(t)
	f.hold = writeOtherCompaniesHoldout(t, filepath.Join(f.dir, "hold_other_filers"), true, spec.BoardKOSPI)
	if rc := f.court("H_NEW_FILERS", "--holdout-manifest="+f.hold, "--holdout-start=2025-01-01", "--holdout-end=2025-12-31", "--unlock-holdout", "--receipt-out="+filepath.Join(f.dir, "r.json")); rc != 0 {
		t.Fatalf("exit=%d, want 0 (PROVEN_VALID)", rc)
	}
}

func TestCourtCatalogNamesEveryStrategyThatNeedsFilingsToTrade(t *testing.T) {
	t.Parallel()
	var flagged []string
	for _, entry := range strategyRegistryEntries {
		if entry.SelectsByFilings {
			flagged = append(flagged, entry.CLIKey)
		}
	}
	want := []string{"tender", "rights", "buyback_cliff", "dividend_carry", "cb_refix", "nxt_post_disclosure"}
	if !slices.Equal(flagged, want) {
		t.Errorf("strategies that may meet only new companies in the holdout %v, want %v", flagged, want)
	}
	var bars wp9Facts
	wp9CrossSectionBars(&bars, wp9Sessions(timeline.MakeDate(2024, time.January, 2), 60))
	ordersOf := func(key string) int {
		desc, ok := lookupStrategyByCLIKey(key)
		if !ok {
			t.Fatal(key)
		}
		src, meta := bars.factSource()
		defer func() { _ = src.Close() }()
		cap := &w2etfCapture{inner: desc.Factory()}
		if _, err := runtime.Run(context.Background(), wp9CourtConfig(t, meta.Interner, nil), src, cap); err != nil {
			t.Fatal(err)
		}
		return len(cap.decisions)
	}
	if ordersOf("residual_mom") == 0 {
		t.Fatal("setup: a strategy that reads only bars must order on this stream")
	}
	for _, key := range want {
		if n := ordersOf(key); n != 0 {
			t.Errorf("%s ordered in %d decisions without a single filing", key, n)
		}
	}
}
