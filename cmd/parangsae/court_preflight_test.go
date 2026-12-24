package main

import (
	"io/fs"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/streamjsonl"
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
	etf := buildWave1CETFStreamFile(t, f.dir)
	notADir := filepath.Join(f.prereg, "out")
	fresh := filepath.Join(f.dir, "new", "deep")
	for name, extra := range map[string][]string{
		"negative idle rate":                   {"--idle-rate-bps=-300"},
		"overflowing idle rate":                {"--idle-rate-bps=99999999999"},
		"largest idle rate":                    {"--idle-rate-bps=9223372036854775807"},
		"negative cash":                        {"--initial-krw=-5"},
		"no cash":                              {"--initial-krw=0"},
		"cash above the fixed-point range":     {"--initial-krw=92233720369"},
		"cash that cannot earn interest":       {"--initial-krw=92233720368"},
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
		"no cash with a scratch log to create": {"--initial-krw=0", "--scratch-trial-log=" + filepath.Join(fresh, "scratch.jsonl")},
		"dollar account for won stocks":        {"--market=US"},
		"perpetual account for won stocks":     {"--market=CRYPTO_PERP"},
		"benchmark without a price":            {"--track=beta_audit", "--benchmark=069500"},
		"pinned universe absent from stream":   {"--strategy=etf_equal_weight", "--market=KRX_ETF"},
		"regime series absent from stream":     {"--strategy=regime_switch", "--market=KRX_ETF", "--stream=" + etf},
		"holdout file as the stream":           {"--stream=" + f.hold},
		"holdout and stream swapped":           {"--stream=" + f.hold, "--holdout-stream=" + f.dev},
		"holdout file for an ETF strategy":     {"--strategy=etf_cta", "--market=KRX_ETF", "--stream=" + f.hold},
		"holdout file for a pinned universe":   {"--strategy=etf_equal_weight", "--market=KRX_ETF", "--stream=" + f.hold},
		"holdout file for an audit":            {"--track=beta_audit", "--stream=" + f.hold},
		"bar holdout with other symbols":       {"--strategy=etf_cta", "--market=KRX_ETF", "--stream=" + etf, "--holdout-stream=" + f.hold},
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
	rows, err := forward.ReadTrials(f.canonical)
	if err != nil || len(rows) != 1 {
		t.Fatalf("only the corrected run may count, got %d rows err=%v", len(rows), err)
	}
}

func otherCompaniesIn2025() []streamjsonl.Record {
	records := buildCLITenderRecords(2025, 3)
	for i := range records {
		records[i].Symbol = "9" + records[i].Symbol[1:]
	}
	return records
}

func TestCourtRefusesAFilingStrategyOnOtherCompaniesThatNeverFile(t *testing.T) {
	f := wp6NewCourtFixture(t)
	bars := slices.DeleteFunc(otherCompaniesIn2025(), func(r streamjsonl.Record) bool { return r.Kind != "bar" })
	etfs := slices.Clone(bars)
	for i := range etfs {
		etfs[i].Market = "KRX_ETF"
	}
	for name, records := range map[string][]streamjsonl.Record{"stocks": bars, "ETFs": etfs} {
		if err := WriteStreamJSONL(f.hold, records); err != nil {
			t.Fatal(err)
		}
		for _, entry := range courtStrategyCatalog {
			if !entry.selectsByFilings {
				continue
			}
			for _, unlock := range []string{"false", "true"} {
				rc := f.court("H_NO_FILER", "--strategy="+entry.key, "--holdout-stream="+f.hold, "--unlock-holdout="+unlock, "--receipt-out="+filepath.Join(f.dir, "r.json"))
				if rc != 2 {
					t.Errorf("%s on %s without a filing, unlock=%s: exit=%d, want 2", entry.key, name, unlock, rc)
				}
			}
		}
	}
	rows, err := forward.ReadTrials(f.canonical)
	if err != nil || len(rows) != 0 {
		t.Fatalf("a refused holdout must not count a trial, got %+v err=%v", rows, err)
	}
}

func TestCourtJudgesAFilingStrategyOnCompaniesThatFileOnlyInTheHoldout(t *testing.T) {
	f := wp6NewCourtFixture(t)
	if err := WriteStreamJSONL(f.hold, otherCompaniesIn2025()); err != nil {
		t.Fatal(err)
	}
	if rc := f.court("H_NEW_FILERS", "--holdout-stream="+f.hold, "--unlock-holdout", "--receipt-out="+filepath.Join(f.dir, "r.json")); rc != 0 {
		t.Fatalf("exit=%d, want 0 (PROVEN_VALID)", rc)
	}
}

func TestCourtCatalogNamesEveryStrategyThatNeedsFilingsToTrade(t *testing.T) {
	t.Parallel()
	var flagged []string
	for _, entry := range courtStrategyCatalog {
		if entry.selectsByFilings {
			flagged = append(flagged, entry.key)
		}
	}
	want := []string{"tender", "rights", "buyback_cliff", "dividend_carry", "cb_refix", "nxt_post_disclosure"}
	if !slices.Equal(flagged, want) {
		t.Errorf("strategies that may meet only new companies in the holdout %v, want %v", flagged, want)
	}
	var bars wp9Facts
	wp9CrossSectionBars(&bars, wp9Sessions(timeline.MakeDate(2024, time.January, 2), 60))
	stream := bars.stream(t)
	ordersOf := func(key string) int {
		factory, err := resolveStrategyFactory(key)
		if err != nil {
			t.Fatal(err)
		}
		res, err := engine.Run(stream, factory(), wp9CourtConfig(instrument.MarketKRXKOSPI))
		if err != nil {
			t.Fatal(err)
		}
		return len(res.Decisions)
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

func TestCourtAndLiveAgreeOnWhichStrategiesSelectByFilings(t *testing.T) {
	t.Parallel()
	checked := map[bool]int{}
	for _, entry := range courtStrategyCatalog {
		_, _, filingErr := resolveLiveStrategy(entry.key)
		_, _, adapterErr := resolveLiveAdapterStrategy(entry.key)
		if filingErr != nil && adapterErr != nil {
			continue
		}
		if live := filingErr == nil; live != entry.selectsByFilings {
			t.Errorf("%s selects by filings: court %v, live %v", entry.key, entry.selectsByFilings, live)
		}
		checked[entry.selectsByFilings]++
	}
	if checked[true] == 0 || checked[false] == 0 {
		t.Fatalf("setup: both kinds must be compared, got %v", checked)
	}
}
