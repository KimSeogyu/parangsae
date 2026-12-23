package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var wp11RealDataDirFlag = flag.String("realdata", "", "directory with the real-data run (data/real_run); enables TestWP11RealData* checks")

func realDataDir(t *testing.T) string {
	t.Helper()
	dir := strings.TrimSpace(*wp11RealDataDirFlag)
	if dir == "" {
		t.Skip("real-data check: run ./scripts/verify.sh realdata or pass -args -realdata=<dir>")
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("-realdata=%s: %v", dir, err)
	}
	if !info.IsDir() {
		t.Fatalf("-realdata=%s is not a directory", dir)
	}
	return dir
}

func realDataFile(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("real-data file %s: %v", p, err)
	}
	return p
}

type wp11RealDataWorkload struct {
	name     string
	strategy string
	market   string
	stream   string
	prereg   string
	receipt  string
}

var wp11RealDataWorkloads = []wp11RealDataWorkload{
	{name: "etf_cta", strategy: "etf_cta", market: "KRX_ETF", stream: "etf_dev.jsonl", prereg: "prereg_etf_cta.md", receipt: "receipt_etf_cta.json"},
	{name: "etf_risk_parity", strategy: "etf_risk_parity", market: "KRX_ETF", stream: "etf_dev.jsonl", prereg: "prereg_etf_risk_parity.md", receipt: "receipt_etf_rp.json"},
	{name: "tender", strategy: "tender", market: "KRX_KOSPI", stream: "tender_dev_kis.jsonl", prereg: "prereg_tender.md", receipt: "receipt_tender.json"},
}

var wp11RealDataCanonicalStreams = []string{"etf_dev.jsonl", "tender_dev_kis.jsonl"}

var wp11RealDataCalendarTail = []string{"2025-01-02", "2025-01-03", "2025-01-06", "2025-01-07", "2025-01-08"}

func wp11DecodeJSONWithNumbers(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	return out
}

func wp11Sha256FileHex(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func wp11RunCourtReceipt(t *testing.T, dir string, w wp11RealDataWorkload, hypothesis string) []byte {
	t.Helper()
	scratch := t.TempDir()
	receiptPath := filepath.Join(scratch, "receipt.json")
	code := run([]string{"court",
		"--strategy", w.strategy,
		"--market", w.market,
		"--liquidity-policy", "volume_cap",
		"--stream", realDataFile(t, dir, w.stream),
		"--prereg", realDataFile(t, dir, w.prereg),
		"--hypothesis", hypothesis,
		"--scratch-trial-log", filepath.Join(scratch, "trials.jsonl"),
		"--receipt-out", receiptPath,
	})
	if code != 1 && code != exitUncountedPass {
		t.Fatalf("%s: court exited %d", w.name, code)
	}
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatalf("%s: court exited %d without a receipt: %v", w.name, code, err)
	}
	return raw
}

var wp11ReceiptFieldsIndependentOfTrialCount = []string{"strategy_name", "hypothesis_id", "prereg_sha256", "net_excess_ticks", "risk_free_end_ticks", "final_equity_ticks"}

var wp11ReceiptAppendixFieldsIndependentOfTrialCount = []string{"total_trades", "winning_trades", "win_rate", "annual_sharpe", "max_drawdown", "pnl_hhi", "rejected_count"}

func wp11DiffReceiptField(name string, stored, fresh map[string]any, key string) []string {
	sv, sok := stored[key]
	fv, fok := fresh[key]
	switch {
	case !sok || !fok:
		return []string{fmt.Sprintf("%s missing (stored=%v fresh=%v)", name, sok, fok)}
	case !reflect.DeepEqual(sv, fv):
		return []string{fmt.Sprintf("%s stored=%v fresh=%v", name, sv, fv)}
	}
	return nil
}

func wp11DiffReceiptsIgnoringTrialCount(stored, fresh map[string]any) []string {
	var diffs []string
	for _, k := range wp11ReceiptFieldsIndependentOfTrialCount {
		diffs = append(diffs, wp11DiffReceiptField(k, stored, fresh, k)...)
	}
	sp, _ := stored["propositions"].([]any)
	fp, _ := fresh["propositions"].([]any)
	if len(sp) < 3 || len(fp) < 3 {
		return append(diffs, fmt.Sprintf("propositions stored=%d fresh=%d, want >= 3", len(sp), len(fp)))
	}
	for i := 0; i < 3; i++ {
		if !reflect.DeepEqual(sp[i], fp[i]) {
			diffs = append(diffs, fmt.Sprintf("P%d stored=%v fresh=%v", i+1, sp[i], fp[i]))
		}
	}
	sa, _ := stored["appendix"].(map[string]any)
	fa, _ := fresh["appendix"].(map[string]any)
	for _, k := range wp11ReceiptAppendixFieldsIndependentOfTrialCount {
		diffs = append(diffs, wp11DiffReceiptField("appendix."+k, sa, fa, k)...)
	}
	return diffs
}

func wp11LatestTrialForHypothesis(trialLog []byte, hypothesis string) (map[string]any, error) {
	var latest map[string]any
	for i, line := range strings.Split(string(trialLog), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(line))
		dec.UseNumber()
		var rec map[string]any
		if err := dec.Decode(&rec); err != nil {
			return nil, fmt.Errorf("trial log line %d: %w", i+1, err)
		}
		if rec["hypothesis_id"] == hypothesis {
			latest = rec
		}
	}
	if latest == nil {
		return nil, fmt.Errorf("trial log has no trial for hypothesis %q", hypothesis)
	}
	return latest, nil
}

func wp11StoredTrialRecord(t *testing.T, dir, hypothesis string) map[string]any {
	t.Helper()
	rec, err := wp11LatestTrialForHypothesis(wp11MustReadFile(t, realDataFile(t, dir, "trials.jsonl")), hypothesis)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestWP11RealDataReceiptReproduction(t *testing.T) {
	t.Parallel()
	dir := realDataDir(t)
	for _, w := range wp11RealDataWorkloads {
		t.Run(w.name, func(t *testing.T) {
			stored := wp11DecodeJSONWithNumbers(t, wp11MustReadFile(t, realDataFile(t, dir, w.receipt)))
			hypothesis, _ := stored["hypothesis_id"].(string)
			if hypothesis == "" {
				t.Fatalf("%s has no hypothesis_id", w.receipt)
			}
			trial := wp11StoredTrialRecord(t, dir, hypothesis)
			if got, want := wp11Sha256FileHex(t, realDataFile(t, dir, w.stream)), trial["data_sha256"]; got != want {
				t.Errorf("%s was produced from data_sha256=%v but %s now hashes to %s; the stored receipt is stale", w.receipt, want, w.stream, got)
			}
			if got, want := wp11Sha256FileHex(t, realDataFile(t, dir, w.prereg)), stored["prereg_sha256"]; got != want {
				t.Errorf("%s records prereg_sha256=%v but %s hashes to %s", w.receipt, want, w.prereg, got)
			}
			fresh := wp11DecodeJSONWithNumbers(t, wp11RunCourtReceipt(t, dir, w, hypothesis))
			for _, d := range wp11DiffReceiptsIgnoringTrialCount(stored, fresh) {
				t.Errorf("%s not reproduced: %s", w.receipt, d)
			}
		})
	}
}

func wp11MustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func wp11RealDataProbeFactory() func() engine.Strategy {
	return func() engine.Strategy {
		return wp11NewOracleProbe(map[string][][2]string{
			"119860": {{"2024-04-29", "2024-09-02"}},
			"456040": {{"2024-04-22", "2024-05-03"}},
			"003200": {{"2023-03-27", "2023-04-18"}},
			"048260": {{"2023-07-10", "2023-08-07"}},
			"115390": {{"2023-10-04", "2023-10-20"}},
			"062860": {{"2024-11-04", "2099-01-01"}},
			"000240": {{"2023-12-18", "2023-12-26"}},
			"000880": {{"2023-12-18", "2023-12-22"}},
			"005390": {{"2024-12-16", "2024-12-26"}},
			"009180": {{"2024-12-16", "2024-12-24"}},
		}, map[string]int64{"048260": 15})
	}
}

func TestWP11RealDataEngineMatchesOracle(t *testing.T) {
	t.Parallel()
	dir := realDataDir(t)
	holdout := timeline.MakeDate(2025, time.January, 1)
	var tail []wp11OracleDate
	for _, s := range wp11RealDataCalendarTail {
		tail = append(tail, wp11MustOracleDate(t, s))
	}
	etfPath := realDataFile(t, dir, "etf_dev.jsonl")
	tenderPath := realDataFile(t, dir, "tender_dev_kis.jsonl")
	etfRecs, tenderRecs := wp11LoadOracleRecords(t, etfPath), wp11LoadOracleRecords(t, tenderPath)
	cal := wp11NewOracleCalendar(tail, etfRecs, tenderRecs)
	etfStream, tenderStream := wp11LoadEngineStream(t, etfPath), wp11LoadEngineStream(t, tenderPath)
	type realCase struct {
		wp11OracleCase
		etf bool
	}
	var cases []realCase
	for _, s := range []string{"etf_cta", "etf_risk_parity"} {
		f := wp11StrategyFactoryForTest(t, s)
		cases = append(cases,
			realCase{wp11OracleCase{name: s + "_base", factory: f, costMarket: instrument.MarketKRXETF, delay: 1}, true},
			realCase{wp11OracleCase{name: s + "_delay2", factory: f, costMarket: instrument.MarketKRXETF, delay: 2}, true},
			realCase{wp11OracleCase{name: s + "_cost2x", factory: f, costMarket: instrument.MarketKRXETF, delay: 1, cost2x: true}, true},
			realCase{wp11OracleCase{name: s + "_cap10bps", factory: f, costMarket: instrument.MarketKRXETF, delay: 1, partBps: 10}, true},
		)
	}
	for _, liquidity := range []instrument.LiquidityPolicy{instrument.LiquidityVolumeCap, instrument.LiquidityETFLP} {
		for _, c := range defaultCapOracleVariants("etf_cta", wp11StrategyFactoryForTest(t, "etf_cta"), liquidity) {
			cases = append(cases, realCase{c, true})
		}
	}
	tender := wp11StrategyFactoryForTest(t, "tender")
	cases = append(cases,
		realCase{wp11OracleCase{name: "tender_base", factory: tender, costMarket: instrument.MarketKRXKOSPI, delay: 1}, false},
		realCase{wp11OracleCase{name: "tender_delay2", factory: tender, costMarket: instrument.MarketKRXKOSPI, delay: 2}, false},
		realCase{wp11OracleCase{name: "tender_cost2x", factory: tender, costMarket: instrument.MarketKRXKOSPI, delay: 1, cost2x: true}, false},
		realCase{wp11OracleCase{name: "tender_cap10bps", factory: tender, costMarket: instrument.MarketKRXKOSPI, delay: 1, partBps: 10}, false},
		realCase{wp11OracleCase{name: "probe_base", factory: wp11RealDataProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 1}, false},
		realCase{wp11OracleCase{name: "probe_delay2", factory: wp11RealDataProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 2}, false},
		realCase{wp11OracleCase{name: "probe_cap10bps", factory: wp11RealDataProbeFactory(), costMarket: instrument.MarketKRXKOSPI, delay: 1, partBps: 10}, false},
	)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stream, recs := tenderStream, tenderRecs
			if c.etf {
				stream, recs = etfStream, etfRecs
			}
			out := wp11RunOracleCase(t, stream, recs, cal, holdout, c.wp11OracleCase, nil)
			wp11ReportOracleDiffs(t, c.name, out)
			if out.abort != "" {
				t.Fatalf("%s: engine and oracle both aborted on real data, so nothing was compared: %s", c.name, out.abort)
			}
			if out.fills == 0 {
				t.Errorf("%s: zero fills on real data; the differential is vacuous", c.name)
			}
			wp11AssertFillsWithinParticipationCap(t, c.name, c.partBps, out)
			if c.partBps > 0 {
				assertLiquidityPolicyBinds(t, c.wp11OracleCase, out)
			}
			t.Logf("%s: fills=%d max_participation_bps=%d cap_limited=%d rejects=%v", c.name, out.fills, out.maxParticipationBps, out.capLimited, out.rejectReasons)
		})
	}
}

const wp11ReceiptFixture = `{"status":"REFUTED","strategy_name":"s","hypothesis_id":"h","prereg_sha256":"p","cumulative_trials_m":1,
"propositions":[{"index":1,"passed":true,"summary":"a"},{"index":2,"passed":true,"summary":"b"},{"index":3,"passed":false,"summary":"c"},{"index":4,"passed":false,"summary":"DSR=0.5 at M=1"}],
"net_excess_ticks":-1572300823848530,"risk_free_end_ticks":10938961270197378,"final_equity_ticks":9366660446348848,
"appendix":{"total_trades":3,"winning_trades":2,"win_rate":0.6,"annual_sharpe":0.3,"max_drawdown":0.09,"dsr":0.5,"pnl_hhi":0.4,"rejected_count":1}}`

func TestWP11ReceiptReproductionUsesLatestTrialOfHypothesis(t *testing.T) {
	t.Parallel()
	trialLog := []byte(`{"trial_seq":1,"hypothesis_id":"h1","data_sha256":"old"}
{"trial_seq":2,"hypothesis_id":"h2","data_sha256":"other"}

{"trial_seq":3,"hypothesis_id":"h1","data_sha256":"rebaselined"}
`)
	rec, err := wp11LatestTrialForHypothesis(trialLog, "h1")
	if err != nil {
		t.Fatal(err)
	}
	if rec["data_sha256"] != "rebaselined" || rec["trial_seq"] != json.Number("3") {
		t.Fatalf("re-run hypothesis h1 resolved to %v, want the latest trial (seq 3, data_sha256 rebaselined)", rec)
	}
	if _, err := wp11LatestTrialForHypothesis(trialLog, "h3"); err == nil || !strings.Contains(err.Error(), "no trial for hypothesis") {
		t.Fatalf("missing hypothesis must be an error, got %v", err)
	}
	if _, err := wp11LatestTrialForHypothesis(append(trialLog, []byte("{not json\n")...), "h1"); err == nil || !strings.Contains(err.Error(), "line 5") {
		t.Fatalf("a corrupt trial log line must be an error naming the line, got %v", err)
	}
}

func TestWP11ReceiptComparisonIgnoresOnlyTrialCountFields(t *testing.T) {
	t.Parallel()
	stored := wp11DecodeJSONWithNumbers(t, []byte(wp11ReceiptFixture))
	sameButM := wp11DecodeJSONWithNumbers(t, []byte(strings.NewReplacer(`"status":"REFUTED"`, `"status":"DEV_PASS"`, `"cumulative_trials_m":1`, `"cumulative_trials_m":3`, "DSR=0.5 at M=1", "DSR=0.2 at M=3", `"dsr":0.5`, `"dsr":0.2`).Replace(wp11ReceiptFixture)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, sameButM); len(d) != 0 {
		t.Fatalf("trial-count-only changes must be ignored, got %v", d)
	}
	equityOffByOneTick := wp11DecodeJSONWithNumbers(t, []byte(strings.Replace(wp11ReceiptFixture, "9366660446348848", "9366660446348849", 1)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, equityOffByOneTick); len(d) != 1 || !strings.HasPrefix(d[0], "final_equity_ticks") {
		t.Fatalf("a one-tick final equity change must be the only reported diff, got %v", d)
	}
	withoutEquity := wp11DecodeJSONWithNumbers(t, []byte(strings.Replace(wp11ReceiptFixture, `"final_equity_ticks":9366660446348848,`, "", 1)))
	if d := wp11DiffReceiptsIgnoringTrialCount(withoutEquity, withoutEquity); len(d) != 1 || !strings.Contains(d[0], "missing") {
		t.Fatalf("a field missing from both receipts must be reported, got %v", d)
	}
	p3Flip := wp11DecodeJSONWithNumbers(t, []byte(strings.Replace(wp11ReceiptFixture, `"passed":false,"summary":"c"`, `"passed":true,"summary":"c"`, 1)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, p3Flip); len(d) != 1 || !strings.HasPrefix(d[0], "P3") {
		t.Fatalf("a P3 verdict change must be reported, got %v", d)
	}
}
