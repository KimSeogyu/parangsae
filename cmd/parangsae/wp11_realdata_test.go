package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var wp11RealDataDirFlag = flag.String("realdata", "", "directory with the pinned real-data set (data/realdata_20261224); enables TestWP11RealData* checks")

const (
	causeInput   = "INPUT"
	causeReceipt = "RECEIPT"
	causeEngine  = "ENGINE"
)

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
		t.Fatalf("%s: real-data file: %v", causeInput, err)
	}
	return p
}

func realDataRecords(t *testing.T, dir, name string) []wp11OracleRecord {
	t.Helper()
	recs, err := wp11ReadOracleRecords(realDataFile(t, dir, name))
	if err != nil {
		t.Fatalf("%s: %s: %v", causeInput, name, err)
	}
	return recs
}

type realDataStream struct {
	facts *timeline.Stream
	recs  []wp11OracleRecord
}

func loadRealDataStream(t *testing.T, dir, name string) realDataStream {
	t.Helper()
	facts, _, err := LoadStreamJSONL(realDataFile(t, dir, name))
	if err != nil {
		t.Fatalf("%s: %s: %v", causeInput, name, err)
	}
	return realDataStream{facts: facts, recs: realDataRecords(t, dir, name)}
}

const pinnedInputManifestPath = "testdata/realdata_manifest.json"

type pinnedInput struct {
	SHA256       string   `json:"sha256"`
	Source       string   `json:"source"`
	SourceSHA256 string   `json:"source_sha256,omitempty"`
	Corrections  []string `json:"corrections,omitempty"`
}

type pinnedInputManifest struct {
	Dataset string                 `json:"dataset"`
	Files   map[string]pinnedInput `json:"files"`
}

func loadPinnedInputManifest(t *testing.T) pinnedInputManifest {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(wp11MustReadFile(t, pinnedInputManifestPath)))
	dec.DisallowUnknownFields()
	var m pinnedInputManifest
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("%s: %v", pinnedInputManifestPath, err)
	}
	return m
}

func (m pinnedInputManifest) mismatches(dir string) []string {
	var issues []string
	for _, name := range slices.Sorted(maps.Keys(m.Files)) {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			issues = append(issues, fmt.Sprintf("%s of %s cannot be read: %v", name, m.Dataset, err))
			continue
		}
		if got := sha256Hex(raw); got != m.Files[name].SHA256 {
			issues = append(issues, fmt.Sprintf("%s has SHA-256 %s, but %s pins %s", name, got, m.Dataset, m.Files[name].SHA256))
		}
	}
	return issues
}

type wp11RealDataWorkload struct {
	name     string
	strategy string
	stream   string
	prereg   string
	receipt  string
}

var wp11RealDataWorkloads = []wp11RealDataWorkload{
	{name: "etf_cta", strategy: "etf_cta", stream: "etf_dev.jsonl", prereg: "prereg_etf_cta.md", receipt: "receipt_etf_cta.json"},
	{name: "etf_risk_parity", strategy: "etf_risk_parity", stream: "etf_dev.jsonl", prereg: "prereg_etf_risk_parity.md", receipt: "receipt_etf_rp.json"},
	{name: "tender", strategy: "tender", stream: "tender_dev_kis.jsonl", prereg: "prereg_tender.md", receipt: "receipt_tender.json"},
}

var wp11RealDataCanonicalStreams = []struct {
	name          string
	filingWindows bool
}{
	{name: "etf_dev.jsonl"},
	{name: "etf_sector.jsonl"},
	{name: "tender_dev_kis.jsonl", filingWindows: true},
}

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
	return sha256Hex(wp11MustReadFile(t, path))
}

func receiptRunConfig(receipt map[string]any) (forward.TrialConfig, error) {
	provenance, _ := receipt["provenance"].(map[string]any)
	raw, err := json.Marshal(provenance["config"])
	if err != nil {
		return forward.TrialConfig{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var cfg forward.TrialConfig
	if err := dec.Decode(&cfg); err != nil {
		return forward.TrialConfig{}, fmt.Errorf("provenance.config: %w", err)
	}
	if cfg.CostMarket == "" || cfg.InitialCashTicks <= 0 {
		return forward.TrialConfig{}, fmt.Errorf("provenance.config records no market and initial cash to rerun: %s", raw)
	}
	return cfg, nil
}

func courtArgsOf(cfg forward.TrialConfig) []string {
	policy := cfg.LiquidityPolicy
	if policy == instrument.FormatLiquidityPolicy(instrument.LiquidityVolumeCap) {
		policy = "volume_cap"
	}
	return []string{
		"--track", "alpha",
		"--market", cfg.CostMarket,
		"--liquidity-policy", policy,
		"--max-participation-bps", strconv.FormatInt(cfg.MaxParticipationBps, 10),
		"--initial-krw", strconv.FormatInt(cfg.InitialCashTicks/fixed.Scale, 10),
		"--idle-rate-bps", strconv.FormatInt(cfg.IdleCashRateBps, 10),
	}
}

func wp11RunCourtReceipt(t *testing.T, dir string, w wp11RealDataWorkload, stored map[string]any) []byte {
	t.Helper()
	cfg, err := receiptRunConfig(stored)
	if err != nil {
		t.Fatalf("%s: %s: %v", causeReceipt, w.receipt, err)
	}
	hypothesis, _ := stored["hypothesis_id"].(string)
	scratch := t.TempDir()
	receiptPath := filepath.Join(scratch, "receipt.json")
	code := run(append([]string{"court",
		"--strategy", w.strategy,
		"--stream", realDataFile(t, dir, w.stream),
		"--prereg", realDataFile(t, dir, w.prereg),
		"--hypothesis", hypothesis,
		"--scratch-trial-log", filepath.Join(scratch, "trials.jsonl"),
		"--receipt-out", receiptPath,
	}, courtArgsOf(cfg)...))
	if code != 1 && code != exitUncountedPass {
		t.Fatalf("%s: %s: court exited %d", causeReceipt, w.name, code)
	}
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatalf("%s: %s: court exited %d without a receipt: %v", causeReceipt, w.name, code, err)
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

func diffReceiptProvenance(stored, fresh map[string]any) []string {
	sp, _ := stored["provenance"].(map[string]any)
	fp, _ := fresh["provenance"].(map[string]any)
	var diffs []string
	for _, k := range []string{"data_sha256", "stream_sha256"} {
		diffs = append(diffs, wp11DiffReceiptField("provenance."+k, sp, fp, k)...)
	}
	sc, _ := sp["config"].(map[string]any)
	fc, _ := fp["config"].(map[string]any)
	if len(sc) == 0 || len(fc) == 0 {
		return append(diffs, fmt.Sprintf("provenance.config missing (stored=%d fields, fresh=%d fields)", len(sc), len(fc)))
	}
	fields := maps.Clone(sc)
	maps.Copy(fields, fc)
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		diffs = append(diffs, wp11DiffReceiptField("provenance.config."+k, sc, fc, k)...)
	}
	return diffs
}

func wp11DiffReceiptsIgnoringTrialCount(stored, fresh map[string]any) []string {
	diffs := diffReceiptProvenance(stored, fresh)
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
		t.Fatalf("%s: trials.jsonl: %v", causeInput, err)
	}
	return rec
}

func TestWP11RealDataReceiptReproduction(t *testing.T) {
	t.Parallel()
	dir := realDataDir(t)
	for _, issue := range loadPinnedInputManifest(t).mismatches(dir) {
		t.Errorf("%s: %s", causeInput, issue)
	}
	for _, w := range wp11RealDataWorkloads {
		t.Run(w.name, func(t *testing.T) {
			stored := wp11DecodeJSONWithNumbers(t, wp11MustReadFile(t, realDataFile(t, dir, w.receipt)))
			hypothesis, _ := stored["hypothesis_id"].(string)
			if hypothesis == "" {
				t.Fatalf("%s: %s has no hypothesis_id", causeInput, w.receipt)
			}
			trial := wp11StoredTrialRecord(t, dir, hypothesis)
			if got, want := wp11Sha256FileHex(t, realDataFile(t, dir, w.stream)), trial["data_sha256"]; got != want {
				t.Errorf("%s: %s was produced from data_sha256=%v but %s now hashes to %s", causeInput, w.receipt, want, w.stream, got)
			}
			if got, want := wp11Sha256FileHex(t, realDataFile(t, dir, w.prereg)), stored["prereg_sha256"]; got != want {
				t.Errorf("%s: %s records prereg_sha256=%v but %s hashes to %s", causeInput, w.receipt, want, w.prereg, got)
			}
			if t.Failed() {
				return
			}
			fresh := wp11DecodeJSONWithNumbers(t, wp11RunCourtReceipt(t, dir, w, stored))
			for _, d := range wp11DiffReceiptsIgnoringTrialCount(stored, fresh) {
				t.Errorf("%s: %s not reproduced: %s", causeReceipt, w.receipt, d)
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

var realDataProbeWindows = map[string][][2]string{
	"000240": {{"2023-12-18", "2023-12-26"}},
	"003200": {{"2023-03-27", "2023-04-18"}},
	"048260": {{"2023-06-12", "2099-01-01"}},
	"119860": {{"2024-08-20", "2024-09-02"}},
	"185750": {{"2018-12-17", "2019-01-03"}, {"2020-12-17", "2020-12-28"}, {"2022-12-19", "2022-12-28"}},
	"220630": {{"2022-03-14", "2099-01-01"}},
	"225530": {{"2016-09-20", "2016-10-04"}},
	"353810": {{"2020-12-15", "2021-01-12"}},
	"900130": {{"2017-07-14", "2099-01-01"}},
	"900290": {{"2021-12-03", "2021-12-08"}},
}

func wp11RealDataProbeFactory() engine.Strategy {
	return wp11NewOracleProbe(realDataProbeWindows, map[string]int64{"048260": 15})
}

type realDataOracleCase struct {
	wp11OracleCase
	data          realDataStream
	mustFill      []string
	staysBelowCap bool
}

func realDataOracleCases(t *testing.T, etf, sector, tender realDataStream) []realDataOracleCase {
	t.Helper()
	var cases []realDataOracleCase
	add := func(data realDataStream, variants ...wp11OracleCase) {
		for _, c := range variants {
			cases = append(cases, realDataOracleCase{wp11OracleCase: c, data: data})
		}
	}
	for _, s := range []string{"etf_cta", "etf_risk_parity"} {
		f := wp11StrategyFactoryForTest(t, s)
		add(etf,
			wp11OracleCase{name: s + "_base", factory: f, costMarket: instrument.MarketKRXETF, delay: 1},
			wp11OracleCase{name: s + "_delay2", factory: f, costMarket: instrument.MarketKRXETF, delay: 2},
			wp11OracleCase{name: s + "_cost2x", factory: f, costMarket: instrument.MarketKRXETF, delay: 1, cost2x: true},
			wp11OracleCase{name: s + "_cap10bps", factory: f, costMarket: instrument.MarketKRXETF, delay: 1, partBps: 10},
		)
	}
	for _, liquidity := range []instrument.LiquidityPolicy{instrument.LiquidityVolumeCap, instrument.LiquidityETFLP} {
		add(etf, defaultCapOracleVariants("etf_cta", wp11StrategyFactoryForTest(t, "etf_cta"), liquidity)...)
		for _, s := range w2etfCases() {
			data := etf
			if slices.Equal(s.assets, w2etfSectors) {
				data = sector
			}
			add(data, defaultCapOracleVariants(s.key, wp11StrategyFactoryForTest(t, s.key), liquidity)...)
		}
	}
	f := wp11StrategyFactoryForTest(t, "tender")
	for _, c := range defaultCapOracleVariants("tender", f, instrument.LiquidityVolumeCap) {
		c.costMarket = instrument.MarketKRXKOSPI
		cases = append(cases, realDataOracleCase{wp11OracleCase: c, data: tender, staysBelowCap: c.delay == 1})
	}
	add(tender,
		wp11OracleCase{name: "tender_base", factory: f, costMarket: instrument.MarketKRXKOSPI, delay: 1},
		wp11OracleCase{name: "tender_delay2", factory: f, costMarket: instrument.MarketKRXKOSPI, delay: 2},
		wp11OracleCase{name: "tender_cost2x", factory: f, costMarket: instrument.MarketKRXKOSPI, delay: 1, cost2x: true},
		wp11OracleCase{name: "tender_cap10bps", factory: f, costMarket: instrument.MarketKRXKOSPI, delay: 1, partBps: 10},
	)
	for _, c := range []wp11OracleCase{
		{name: "probe_base", factory: wp11RealDataProbeFactory, costMarket: instrument.MarketKRXKOSPI, delay: 1},
		{name: "probe_delay2", factory: wp11RealDataProbeFactory, costMarket: instrument.MarketKRXKOSPI, delay: 2},
		{name: "probe_cap10bps", factory: wp11RealDataProbeFactory, costMarket: instrument.MarketKRXKOSPI, delay: 1, partBps: 10},
	} {
		cases = append(cases, realDataOracleCase{wp11OracleCase: c, data: tender, mustFill: slices.Sorted(maps.Keys(realDataProbeWindows))})
	}
	return cases
}

func TestWP11RealDataEngineMatchesOracle(t *testing.T) {
	t.Parallel()
	dir := realDataDir(t)
	holdout := timeline.MakeDate(2025, time.January, 1)
	var tail []wp11OracleDate
	for _, s := range wp11RealDataCalendarTail {
		tail = append(tail, wp11MustOracleDate(t, s))
	}
	etf, sector, tender := loadRealDataStream(t, dir, "etf_dev.jsonl"), loadRealDataStream(t, dir, "etf_sector.jsonl"), loadRealDataStream(t, dir, "tender_dev_kis.jsonl")
	cal := wp11NewOracleCalendar(tail, etf.recs, tender.recs)
	for _, c := range realDataOracleCases(t, etf, sector, tender) {
		t.Run(c.name, func(t *testing.T) {
			out := wp11RunOracleCase(t, c.data.facts, c.data.recs, cal, holdout, c.wp11OracleCase, nil)
			wp11ReportOracleDiffs(t, c.name, out)
			if out.abort != "" {
				t.Fatalf("%s: %s: engine and oracle both aborted on real data, so nothing was compared: %s", causeInput, c.name, out.abort)
			}
			wp11AssertFillsWithinParticipationCap(t, c.name, c.partBps, out)
			if len(out.diffs) > 0 {
				return
			}
			if out.fills == 0 {
				t.Errorf("%s: %s: zero fills on real data; the differential is vacuous", causeInput, c.name)
			}
			for _, sym := range c.mustFill {
				if !out.filledSymbols[sym] {
					t.Errorf("%s: %s: the probe window of %s fills nothing in this stream", causeInput, c.name, sym)
				}
			}
			switch {
			case c.partBps == 0:
			case c.staysBelowCap:
				if out.capLimited > 0 {
					t.Errorf("%s: %s: the %d bps cap now limits %d orders, so this case must be checked like the other capped ones", causeInput, c.name, c.partBps, out.capLimited)
				}
			case c.liquidity == instrument.LiquidityVolumeCap:
				wp11AssertCapBinds(t, c.name, c.partBps, out)
			case out.maxProviderFillToBarBps <= c.partBps:
				t.Errorf("%s: %s: no ETF fill took more than %d bps of its bar's volume (largest %d bps), so the etf_lp exemption is untested", causeInput, c.name, c.partBps, out.maxProviderFillToBarBps)
			}
			t.Logf("%s: fills=%d max_participation_bps=%d provider_fill_to_bar_bps=%d cap_limited=%d rejects=%v", c.name, out.fills, out.maxParticipationBps, out.maxProviderFillToBarBps, out.capLimited, out.rejectReasons)
		})
	}
}

const wp11ReceiptFixture = `{"status":"REFUTED","strategy_name":"s","hypothesis_id":"h","prereg_sha256":"p","cumulative_trials_m":1,
"provenance":{"code_version":"parangsae-court/sha256:old","data_sha256":"d","stream_sha256":"s","config":{"cost_market":"KRX_ETF","initial_cash_ticks":10000000000000000,"idle_cash_rate_bps":300,"max_participation_bps":0},"trial_log":{"seq":1,"record_sha256":"r1","canonical":false}},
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
	otherCodeVersion := wp11DecodeJSONWithNumbers(t, []byte(strings.NewReplacer("sha256:old", "sha256:new", `"seq":1,"record_sha256":"r1"`, `"seq":7,"record_sha256":"r7"`).Replace(wp11ReceiptFixture)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, otherCodeVersion); len(d) != 0 {
		t.Fatalf("a new code version or trial log row alone must not break reproduction, got %v", d)
	}
	otherCap := wp11DecodeJSONWithNumbers(t, []byte(strings.Replace(wp11ReceiptFixture, `"max_participation_bps":0`, `"max_participation_bps":1000`, 1)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, otherCap); len(d) != 1 || !strings.HasPrefix(d[0], "provenance.config.max_participation_bps") {
		t.Fatalf("a changed run configuration must be the only reported diff, got %v", d)
	}
	addedPolicy := wp11DecodeJSONWithNumbers(t, []byte(strings.Replace(wp11ReceiptFixture, `"max_participation_bps":0`, `"max_participation_bps":0,"liquidity_policy":"etf_lp"`, 1)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, addedPolicy); len(d) != 1 || !strings.Contains(d[0], "liquidity_policy missing") {
		t.Fatalf("a setting recorded in only one receipt must be reported, got %v", d)
	}
	otherData := wp11DecodeJSONWithNumbers(t, []byte(strings.Replace(wp11ReceiptFixture, `"data_sha256":"d"`, `"data_sha256":"e"`, 1)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, otherData); len(d) != 1 || !strings.HasPrefix(d[0], "provenance.data_sha256") {
		t.Fatalf("a run on other data must be reported, got %v", d)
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

func TestReceiptReproductionRunsTheStoredConfigurationNotTheCourtDefaults(t *testing.T) {
	t.Parallel()
	cfg, err := receiptRunConfig(wp11DecodeJSONWithNumbers(t, []byte(wp11ReceiptFixture)))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--track", "alpha", "--market", "KRX_ETF", "--liquidity-policy", "volume_cap", "--max-participation-bps", "0", "--initial-krw", "100000000", "--idle-rate-bps", "300"}
	if got := courtArgsOf(cfg); !slices.Equal(got, want) {
		t.Fatalf("court arguments = %q, want %q", got, want)
	}
	if _, err := receiptRunConfig(map[string]any{"hypothesis_id": "h"}); err == nil {
		t.Fatal("a receipt without provenance.config must be refused instead of rerun with zero values")
	}
}

func TestPinnedInputManifestCoversEveryFileTheGateReads(t *testing.T) {
	t.Parallel()
	read := map[string]bool{"trials.jsonl": true}
	for _, s := range wp11RealDataCanonicalStreams {
		read[s.name] = true
	}
	for _, w := range wp11RealDataWorkloads {
		read[w.stream], read[w.prereg], read[w.receipt] = true, true, true
	}
	m := loadPinnedInputManifest(t)
	if got, want := slices.Sorted(maps.Keys(m.Files)), slices.Sorted(maps.Keys(read)); !slices.Equal(got, want) {
		t.Errorf("%s pins %q, but the gate reads %q", pinnedInputManifestPath, got, want)
	}
	for name, f := range m.Files {
		if raw, err := hex.DecodeString(f.SHA256); err != nil || len(raw) != sha256.Size || f.Source == "" {
			t.Errorf("%s: %s needs a SHA-256 and a source, got %+v", pinnedInputManifestPath, name, f)
		}
	}
}

func TestPinnedInputManifestReportsChangedAndMissingFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m := pinnedInputManifest{Dataset: "pinned", Files: map[string]pinnedInput{"kept": {SHA256: sha256Hex([]byte("a"))}, "changed": {SHA256: sha256Hex([]byte("b"))}, "missing": {SHA256: sha256Hex([]byte("c"))}}}
	for name, body := range map[string]string{"kept": "a", "changed": "x"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := m.mismatches(dir)
	if len(got) != 2 || !strings.HasPrefix(got[0], "changed has SHA-256") || !strings.HasPrefix(got[1], "missing of pinned cannot be read") {
		t.Fatalf("mismatches = %q, want the changed and the missing file", got)
	}
}
