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

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/storage/parquet"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var wp11RealDataDirFlag = flag.String("realdata", "", "directory with the pinned real-data set; enables TestWP11RealData* checks")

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
	p := filepath.Join(dir, filepath.FromSlash(name))
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("%s: real-data file: %v", causeInput, err)
	}
	return p
}

func realDataRecords(t *testing.T, dir, name string) []wp11OracleRecord {
	t.Helper()
	facts, meta := wp5ReadManifestFacts(t, realDataFile(t, dir, name))
	return wp11OracleRecordsFromFacts(facts, meta.Interner)
}

type realDataStream struct {
	fac  forward.FactIteratorFactory
	path string
	recs []wp11OracleRecord
}

func loadRealDataStream(t *testing.T, dir, name string) realDataStream {
	t.Helper()
	path := realDataFile(t, dir, name)
	fac := parquet.NewFactIteratorFactory()
	t.Cleanup(func() { _ = fac.Close() })
	it, meta, err := fac.Open(path, forward.RangeFilter{})
	if err != nil {
		t.Fatalf("%s: %s: %v", causeInput, name, err)
	}
	defer func() { _ = it.Close() }()
	var facts []timeline.Fact
	for f, ok := it.Next(); ok; f, ok = it.Next() {
		facts = append(facts, f)
	}
	if err := it.Err(); err != nil {
		t.Fatalf("%s: %s: %v", causeInput, name, err)
	}
	return realDataStream{fac: fac, path: path, recs: wp11OracleRecordsFromFacts(facts, meta.Interner)}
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
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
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
	{name: "etf_cta", strategy: "etf_cta", stream: "etf_dev/manifest.json", prereg: "prereg_etf_cta.md", receipt: "receipt_etf_cta.json"},
	{name: "etf_risk_parity", strategy: "etf_risk_parity", stream: "etf_dev/manifest.json", prereg: "prereg_etf_risk_parity.md", receipt: "receipt_etf_rp.json"},
	{name: "tender", strategy: "tender", stream: "tender_dev_kis/manifest.json", prereg: "prereg_tender.md", receipt: "receipt_tender.json"},
}

var wp11RealDataCanonicalStreams = []struct {
	name          string
	filingWindows bool
}{
	{name: "etf_dev/manifest.json"},
	{name: "etf_sector/manifest.json"},
	{name: "tender_dev_kis/manifest.json", filingWindows: true},
}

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

type wp11ReceiptConfig struct {
	AssetClass              string
	LiquidityPolicy         string
	MaxParticipationBps     int64
	InitialCapitalReporting string
	ReportingCurrency       string
	EvalReturnInterval      string
}

func receiptRunConfig(receipt map[string]any) (wp11ReceiptConfig, error) {
	payload, _ := receipt["payload"].(map[string]any)
	if len(payload) == 0 {
		return wp11ReceiptConfig{}, fmt.Errorf("receipt missing payload")
	}
	ac, _ := payload["asset_class"].(string)
	lp, _ := payload["liquidity_policy"].(string)
	rc, _ := payload["reporting_currency"].(string)
	ic, _ := payload["initial_capital_reporting"].(string)
	iv, _ := payload["eval_return_interval"].(string)
	partNum, _ := payload["max_participation_bps"].(json.Number)
	part, err := partNum.Int64()
	if ac == "" || rc == "" || ic == "" || err != nil {
		return wp11ReceiptConfig{}, fmt.Errorf("payload missing run config fields: %v", payload)
	}
	if iv == "" {
		iv = "1d"
	}
	if lp == "" {
		lp = "volume_cap"
	}
	return wp11ReceiptConfig{
		AssetClass: ac, LiquidityPolicy: lp, MaxParticipationBps: part,
		InitialCapitalReporting: ic, ReportingCurrency: rc, EvalReturnInterval: iv,
	}, nil
}

func courtArgsOf(cfg wp11ReceiptConfig) []string {
	return []string{
		"--track", "alpha",
		"--asset-class", cfg.AssetClass,
		"--spec-dir", "../../spec/markets",
		"--liquidity-policy", cfg.LiquidityPolicy,
		"--max-participation-bps", strconv.FormatInt(cfg.MaxParticipationBps, 10),
		"--initial-capital", cfg.ReportingCurrency + ":" + cfg.InitialCapitalReporting,
		"--reporting-currency", cfg.ReportingCurrency,
		"--eval-return-interval", cfg.EvalReturnInterval,
	}
}

func wp11RunCourtReceipt(t *testing.T, dir string, w wp11RealDataWorkload, stored map[string]any) []byte {
	t.Helper()
	cfg, err := receiptRunConfig(stored)
	if err != nil {
		t.Fatalf("%s: %s: %v", causeReceipt, w.receipt, err)
	}
	payload, _ := stored["payload"].(map[string]any)
	hypothesis, _ := payload["hypothesis_id"].(string)
	scratch := t.TempDir()
	receiptPath := filepath.Join(scratch, "receipt.json")
	code := run(append([]string{
		"court",
		"--strategy", w.strategy,
		"--dev-manifest", realDataFile(t, dir, w.stream),
		"--prereg", realDataFile(t, dir, w.prereg),
		"--hypothesis", hypothesis,
		"--scratch-trial-log", filepath.Join(scratch, "trials.jsonl"),
		"--receipt-out", receiptPath,
	}, courtArgsOf(cfg)...))
	if code != 0 && code != 1 && code != 4 {
		t.Fatalf("%s: %s: court exited %d", causeReceipt, w.name, code)
	}
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatalf("%s: %s: court exited %d without receipt: %v", causeReceipt, w.name, code, err)
	}
	return raw
}

var wp11ReceiptPayloadFieldsIndependentOfTrialCount = []string{
	"strategy_id", "hypothesis_id", "prereg_sha256", "dev_manifest_sha256",
	"asset_class", "liquidity_policy", "max_participation_bps",
	"initial_capital_reporting", "reporting_currency", "eval_return_interval",
}

var wp11ReceiptMetricFieldsIndependentOfTrialCount = []string{
	"final_equity", "net_excess", "rf_end", "sharpe", "max_drawdown",
	"win_rate", "pnl_hhi", "trade_count", "fill_count",
}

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

func wp11DiffReceiptsIgnoringTrialCount(storedEnv, freshEnv map[string]any) []string {
	stored, _ := storedEnv["payload"].(map[string]any)
	fresh, _ := freshEnv["payload"].(map[string]any)
	if len(stored) == 0 || len(fresh) == 0 {
		return []string{fmt.Sprintf("payload missing (stored=%d fresh=%d)", len(stored), len(fresh))}
	}
	var diffs []string
	for _, k := range wp11ReceiptPayloadFieldsIndependentOfTrialCount {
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
	sm, _ := stored["metrics"].(map[string]any)
	fm, _ := fresh["metrics"].(map[string]any)
	for _, k := range wp11ReceiptMetricFieldsIndependentOfTrialCount {
		diffs = append(diffs, wp11DiffReceiptField("metrics."+k, sm, fm, k)...)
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
			payload, _ := stored["payload"].(map[string]any)
			hypothesis, _ := payload["hypothesis_id"].(string)
			if hypothesis == "" {
				t.Fatalf("%s: %s has no hypothesis_id", causeInput, w.receipt)
			}
			trial := wp11StoredTrialRecord(t, dir, hypothesis)
			if got, want := wp11Sha256FileHex(t, realDataFile(t, dir, w.stream)), trial["dev_manifest_sha256"]; got != want {
				t.Errorf("%s: %s dev_manifest_sha256=%v but %s hashes to %s", causeInput, w.receipt, want, w.stream, got)
			}
			if got, want := wp11Sha256FileHex(t, realDataFile(t, dir, w.prereg)), payload["prereg_sha256"]; got != want {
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

func wp11RealDataProbeFactory() func() *wp11OracleProbeStrategy {
	return func() *wp11OracleProbeStrategy {
		return wp11NewOracleProbe(realDataProbeWindows, map[string]int64{"048260": 15})
	}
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
			wp11OracleCase{name: s + "_base", factory: f, delay: 1},
			wp11OracleCase{name: s + "_delay2", factory: f, delay: 2},
			wp11OracleCase{name: s + "_cost2x", factory: f, delay: 1, cost2x: true},
			wp11OracleCase{name: s + "_cap10bps", factory: f, delay: 1, partBps: 10},
		)
	}
	for _, liquidity := range []spec.LiquidityPolicy{spec.LiquidityVolumeCap, spec.LiquidityETFLP} {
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
	for _, c := range defaultCapOracleVariants("tender", f, spec.LiquidityVolumeCap) {
		cases = append(cases, realDataOracleCase{wp11OracleCase: c, data: tender, staysBelowCap: c.delay == 1})
	}
	add(tender,
		wp11OracleCase{name: "tender_base", factory: f, delay: 1},
		wp11OracleCase{name: "tender_delay2", factory: f, delay: 2},
		wp11OracleCase{name: "tender_cost2x", factory: f, delay: 1, cost2x: true},
		wp11OracleCase{name: "tender_cap10bps", factory: f, delay: 1, partBps: 10},
	)
	probeMaker := wp11RealDataProbeFactory()
	for _, c := range []wp11OracleCase{
		{name: "probe_base", factory: func() runtime.Strategy { return probeMaker() }, delay: 1},
		{name: "probe_delay2", factory: func() runtime.Strategy { return probeMaker() }, delay: 2},
		{name: "probe_cap10bps", factory: func() runtime.Strategy { return probeMaker() }, delay: 1, partBps: 10},
	} {
		cases = append(cases, realDataOracleCase{wp11OracleCase: c, data: tender, mustFill: slices.Sorted(maps.Keys(realDataProbeWindows))})
	}
	return cases
}

func TestWP11RealDataEngineMatchesOracle(t *testing.T) {
	t.Parallel()
	dir := realDataDir(t)
	holdout := wp9Date("2025-01-01")
	etf, sector, tender := loadRealDataStream(t, dir, "etf_dev/manifest.json"), loadRealDataStream(t, dir, "etf_sector/manifest.json"), loadRealDataStream(t, dir, "tender_dev_kis/manifest.json")
	for _, c := range realDataOracleCases(t, etf, sector, tender) {
		t.Run(c.name, func(t *testing.T) {
			out := wp11RunOracleCase(t, c.data.fac, c.data.path, c.data.recs, holdout, c.wp11OracleCase, nil)
			wp11ReportOracleDiffs(t, c.name, out)
			wp11AssertFillsWithinParticipationCap(t, c.name, c.partBps, out)
			if len(out.diffs) > 0 {
				return
			}
			if out.fills == 0 {
				t.Errorf("%s: %s: zero fills on real data", causeInput, c.name)
			}
			for _, sym := range c.mustFill {
				if !out.filledSymbols[sym] {
					t.Errorf("%s: %s: probe window of %s fills nothing", causeInput, c.name, sym)
				}
			}
			switch {
			case c.partBps == 0:
			case c.staysBelowCap:
				if out.capLimited > 0 {
					t.Errorf("%s: %s: %d bps cap limited %d orders", causeInput, c.name, c.partBps, out.capLimited)
				}
			case c.liquidity == spec.LiquidityVolumeCap:
				wp11AssertCapBinds(t, c.name, c.partBps, out)
			case out.maxProviderFillToBarBps <= c.partBps:
				t.Errorf("%s: %s: no ETF fill > %d bps (largest %d)", causeInput, c.name, c.partBps, out.maxProviderFillToBarBps)
			}
			t.Logf("%s: fills=%d max_part_bps=%d lp_bps=%d cap_limited=%d cancels=%v", c.name, out.fills, out.maxParticipationBps, out.maxProviderFillToBarBps, out.capLimited, out.cancelReasons)
		})
	}
}

const wp11ReceiptFixture = `{"schema_version":2,"payload":{"verdict_status":"REFUTED","strategy_id":"s","hypothesis_id":"h","prereg_sha256":"p","dev_manifest_sha256":"d","asset_class":"KRX_EQUITY","liquidity_policy":"volume_cap","max_participation_bps":0,"initial_capital_reporting":"100000000","reporting_currency":"KRW","eval_return_interval":"1d","cumulative_trials_m":1,"propositions":[{"id":"P1","passed":true,"summary":"a","counterexample":""},{"id":"P2","passed":true,"summary":"b","counterexample":""},{"id":"P3","passed":false,"summary":"c","counterexample":""},{"id":"P4","passed":false,"summary":"DSR=0.5 at M=1","counterexample":""}],"metrics":{"final_equity":"93666604.463488480000","net_excess":"-15723008.238485300000","rf_end":"10938961.270197378000","sharpe":"0.3","dsr":"0.5","max_drawdown":"0.09","win_rate":"0.6","pnl_hhi":"0.4","trade_count":3,"fill_count":3}},"signature_base64":"sig"}`

func TestWP11ReceiptReproductionUsesLatestTrialOfHypothesis(t *testing.T) {
	t.Parallel()
	trialLog := []byte(`{"trial_seq":1,"hypothesis_id":"h1","dev_manifest_sha256":"old"}
{"trial_seq":2,"hypothesis_id":"h2","dev_manifest_sha256":"other"}

{"trial_seq":3,"hypothesis_id":"h1","dev_manifest_sha256":"rebaselined"}
`)
	rec, err := wp11LatestTrialForHypothesis(trialLog, "h1")
	if err != nil {
		t.Fatal(err)
	}
	if rec["dev_manifest_sha256"] != "rebaselined" || rec["trial_seq"] != json.Number("3") {
		t.Fatalf("resolved to %v, want seq 3 rebaselined", rec)
	}
	if _, err := wp11LatestTrialForHypothesis(trialLog, "h3"); err == nil || !strings.Contains(err.Error(), "no trial for hypothesis") {
		t.Fatalf("missing hypothesis must fail, got %v", err)
	}
	if _, err := wp11LatestTrialForHypothesis(append(trialLog, []byte("{not json\n")...), "h1"); err == nil || !strings.Contains(err.Error(), "line 5") {
		t.Fatalf("corrupt line must fail naming line, got %v", err)
	}
}

func TestWP11ReceiptComparisonIgnoresOnlyTrialCountFields(t *testing.T) {
	t.Parallel()
	stored := wp11DecodeJSONWithNumbers(t, []byte(wp11ReceiptFixture))
	sameButM := wp11DecodeJSONWithNumbers(t, []byte(strings.NewReplacer(`"verdict_status":"REFUTED"`, `"verdict_status":"DEV_PASS"`, `"cumulative_trials_m":1`, `"cumulative_trials_m":3`, "DSR=0.5 at M=1", "DSR=0.2 at M=3", `"dsr":"0.5"`, `"dsr":"0.2"`).Replace(wp11ReceiptFixture)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, sameButM); len(d) != 0 {
		t.Fatalf("trial-count-only changes must be ignored, got %v", d)
	}
	otherCap := wp11DecodeJSONWithNumbers(t, []byte(strings.Replace(wp11ReceiptFixture, `"max_participation_bps":0`, `"max_participation_bps":1000`, 1)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, otherCap); len(d) != 1 || !strings.HasPrefix(d[0], "max_participation_bps") {
		t.Fatalf("expected max_participation_bps diff, got %v", d)
	}
	otherData := wp11DecodeJSONWithNumbers(t, []byte(strings.Replace(wp11ReceiptFixture, `"dev_manifest_sha256":"d"`, `"dev_manifest_sha256":"e"`, 1)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, otherData); len(d) != 1 || !strings.HasPrefix(d[0], "dev_manifest_sha256") {
		t.Fatalf("expected dev_manifest_sha256 diff, got %v", d)
	}
	equityOff := wp11DecodeJSONWithNumbers(t, []byte(strings.Replace(wp11ReceiptFixture, "93666604.463488480000", "93666604.463488490000", 1)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, equityOff); len(d) != 1 || !strings.HasPrefix(d[0], "metrics.final_equity") {
		t.Fatalf("expected metrics.final_equity diff, got %v", d)
	}
	p3Flip := wp11DecodeJSONWithNumbers(t, []byte(strings.Replace(wp11ReceiptFixture, `"passed":false,"summary":"c"`, `"passed":true,"summary":"c"`, 1)))
	if d := wp11DiffReceiptsIgnoringTrialCount(stored, p3Flip); len(d) != 1 || !strings.HasPrefix(d[0], "P3") {
		t.Fatalf("expected P3 diff, got %v", d)
	}
}

func TestReceiptReproductionRunsTheStoredConfigurationNotTheCourtDefaults(t *testing.T) {
	t.Parallel()
	cfg, err := receiptRunConfig(wp11DecodeJSONWithNumbers(t, []byte(wp11ReceiptFixture)))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--track", "alpha", "--asset-class", "KRX_EQUITY", "--spec-dir", "../../spec/markets", "--liquidity-policy", "volume_cap", "--max-participation-bps", "0", "--initial-capital", "KRW:100000000", "--reporting-currency", "KRW", "--eval-return-interval", "1d"}
	if got := courtArgsOf(cfg); !slices.Equal(got, want) {
		t.Fatalf("court args = %q, want %q", got, want)
	}
	if _, err := receiptRunConfig(map[string]any{"payload": map[string]any{"hypothesis_id": "h"}}); err == nil {
		t.Fatal("receipt without payload config must be refused")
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
		t.Errorf("%s pins %q, but gate reads %q", pinnedInputManifestPath, got, want)
	}
	for name, f := range m.Files {
		if raw, err := hex.DecodeString(f.SHA256); err != nil || len(raw) != sha256.Size || f.Source == "" {
			t.Errorf("%s: %s needs valid SHA-256 and source, got %+v", pinnedInputManifestPath, name, f)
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
		t.Fatalf("mismatches = %q, want changed and missing", got)
	}
}
