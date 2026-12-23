package court

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func wp6VerdictMap(t *testing.T, v Verdict) map[string]any {
	t.Helper()
	raw, err := MarshalVerdictJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func wp6Obj(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	o, ok := m[key].(map[string]any)
	if !ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		t.Fatalf("receipt lacks object %q; keys=%v", key, keys)
	}
	return o
}

func wp6IsHex64(s any) bool {
	str, ok := s.(string)
	if !ok || len(str) != 64 {
		return false
	}
	_, err := hex.DecodeString(str)
	return err == nil && strings.ToLower(str) == str
}

func wp6TrialLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range bytes.Split(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n")) {
		var row map[string]any
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	return out
}

func TestWP6ReceiptRecordsDataStreamConfigCodeVersionAndTrialAnchor(t *testing.T) {
	cfg := defaultCourtTestConfig()
	cfg.MaxParticipationBps = fixed.NewBps(1000)
	trialLog := scratchTestLog(t, filepath.Join(t.TempDir(), "trials.jsonl"))
	dataSHA := strings.Repeat("d", 64)
	v, err := Judge(TrialRequest{
		HypothesisID:    "H_WP6_PROV",
		PreregSHA256:    strings.Repeat("e", 64),
		DataSHA256:      dataSHA,
		TrialLog:        trialLog,
		Date:            "2026-12-22",
		Stream:          buildSyntheticEdgeStream(2024),
		StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
		Config:          cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := wp6VerdictMap(t, v)
	prov := wp6Obj(t, m, "provenance")
	if prov["data_sha256"] != dataSHA {
		t.Fatalf("provenance.data_sha256=%v, want %s", prov["data_sha256"], dataSHA)
	}
	if !wp6IsHex64(prov["stream_sha256"]) {
		t.Fatalf("provenance.stream_sha256 must be the 64-hex parsed-stream digest, got %v", prov["stream_sha256"])
	}
	if code, _ := prov["code_version"].(string); strings.TrimSpace(code) == "" {
		t.Fatalf("provenance.code_version must be non-empty")
	}
	conf := wp6Obj(t, prov, "config")
	want := map[string]any{
		"cost_market":           "KRX_KOSPI",
		"initial_cash_ticks":    float64(cfg.InitialCash.Ticks()),
		"idle_cash_rate_bps":    float64(350),
		"max_participation_bps": float64(1000),
		"fill_delay_bars":       float64(1),
		"holdout_start":         "2025-01-01",
		"buy_fee_bps":           float64(2),
		"sell_fee_bps":          float64(2),
		"slippage_bps":          float64(10),
	}
	for k, w := range want {
		if conf[k] != w {
			t.Fatalf("provenance.config.%s=%v, want %v (config=%v)", k, conf[k], w, conf)
		}
	}
	if params, _ := conf["strategy_params"].(string); params == "" {
		t.Fatalf("provenance.config.strategy_params must describe the fresh strategy instance")
	}
	anchor := wp6Obj(t, prov, "trial_log")
	if _, hasPath := anchor["path"]; hasPath {
		t.Fatalf("trial_log anchor must not embed a filesystem path (receipts stay location-independent): %v", anchor)
	}
	if anchor["canonical"] != false {
		t.Fatalf("a run on a log outside a repository must anchor canonical=false, got %v", anchor["canonical"])
	}
	if anchor["seq"] != float64(v.CumulativeTrialsM) || v.CumulativeTrialsM != 1 {
		t.Fatalf("trial_log.seq=%v, M=%d; want both 1", anchor["seq"], v.CumulativeTrialsM)
	}
	raw, err := os.ReadFile(trialLog.path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bytes.TrimSuffix(raw, []byte("\n")))
	if anchor["record_sha256"] != hex.EncodeToString(sum[:]) {
		t.Fatalf("trial_log.record_sha256=%v, want sha256 of the stored trial row", anchor["record_sha256"])
	}
	rows := wp6TrialLines(t, trialLog.path)
	if rows[0]["stream_sha256"] != prov["stream_sha256"] || rows[0]["code_version"] != prov["code_version"] {
		t.Fatalf("trial row must carry the same stream_sha256/code_version as the receipt: row=%v prov=%v", rows[0], prov)
	}
	rowConf, ok := rows[0]["config"].(map[string]any)
	if !ok {
		t.Fatalf("trial row lacks config: %v", rows[0])
	}
	for k := range conf {
		if rowConf[k] != conf[k] {
			t.Fatalf("trial row config.%s=%v differs from receipt %v", k, rowConf[k], conf[k])
		}
	}
}

func TestWP6ReceiptAndTrialRowChangeWhenOnlyIdleRateFlagChanges(t *testing.T) {
	trialLog := scratchTestLog(t, filepath.Join(t.TempDir(), "trials.jsonl"))
	var receipts []map[string]any
	for _, bps := range []int64{300, 500} {
		cfg := defaultCourtTestConfig()
		cfg.IdleCashRateBps = fixed.NewBps(bps)
		v, err := Judge(TrialRequest{
			HypothesisID:    "H_WP6_RATE",
			PreregSHA256:    strings.Repeat("f", 64),
			DataSHA256:      strings.Repeat("d", 64),
			TrialLog:        trialLog,
			Stream:          buildSyntheticEdgeStream(2024),
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          cfg,
		})
		if err != nil {
			t.Fatal(err)
		}
		receipts = append(receipts, wp6VerdictMap(t, v))
	}
	rateOf := func(m map[string]any) any {
		return wp6Obj(t, wp6Obj(t, m, "provenance"), "config")["idle_cash_rate_bps"]
	}
	if rateOf(receipts[0]) != float64(300) || rateOf(receipts[1]) != float64(500) {
		t.Fatalf("receipts must record the idle rate actually used: %v vs %v", rateOf(receipts[0]), rateOf(receipts[1]))
	}
	rows := wp6TrialLines(t, trialLog.path)
	if len(rows) != 2 {
		t.Fatalf("expected 2 trial rows, got %d", len(rows))
	}
	for i, want := range []float64{300, 500} {
		c, _ := rows[i]["config"].(map[string]any)
		if c["idle_cash_rate_bps"] != want {
			t.Fatalf("trial row %d config.idle_cash_rate_bps=%v, want %v", i+1, c["idle_cash_rate_bps"], want)
		}
	}
}

func wp6TenderStream(isShareSwap bool) *timeline.Stream {
	d := timeline.MakeDate(2024, time.March, 4)
	ts := timeline.Timestamps{
		Event:     timeline.NewEventTs(d.KSTMarketCloseMicros()),
		Available: timeline.NewAvailableTs(d.KSTMarketCloseMicros()),
	}
	px, _ := fixed.PriceFromInt(12_500)
	doc := tender.OfferDoc{RceptNo: "20240304000001", StockCode: "001010", IsCash: true, IsShareSwap: isShareSwap, OfferPrice: px, Condition: tender.ConditionUnconditionalFull}
	facts := []timeline.Fact{
		mkCourtBarFact(1, d, "001010", 10_000, 0, true),
		{
			TS: ts, Seq: 2, Symbol: "001010", Kind: timeline.FactDisclosure,
			Payload: pit.DisclosureRecord{
				RceptNo: doc.RceptNo, StockCode: doc.StockCode, EventTs: ts.Event, AvailableTs: ts.Available,
				Payload: event.ParsedDisclosure{Family: event.FamilyTender, RceptNo: doc.RceptNo, StockCode: doc.StockCode, AvailableTs: ts.Available, Detail: doc},
			},
		},
	}
	s, err := timeline.NewStream(facts)
	if err != nil {
		panic(err)
	}
	return s
}

func TestWP6StreamDigestSeparatesParserOutputsForSameDataSHA(t *testing.T) {
	digests := map[bool]any{}
	for _, swap := range []bool{false, true} {
		v, err := Judge(TrialRequest{
			HypothesisID:      "H_WP6_PARSER",
			PreregSHA256:      strings.Repeat("a", 64),
			DataSHA256:        strings.Repeat("b", 64),
			CumulativeTrialsM: 1,
			Stream:            wp6TenderStream(swap),
			StrategyFactory:   func() engine.Strategy { return &multiTradeStrat{} },
			Config:            defaultCourtTestConfig(),
		})
		if err != nil {
			t.Fatal(err)
		}
		prov := wp6Obj(t, wp6VerdictMap(t, v), "provenance")
		if prov["data_sha256"] != strings.Repeat("b", 64) {
			t.Fatalf("data_sha256 must be the caller's raw stream hash, got %v", prov["data_sha256"])
		}
		digests[swap] = prov["stream_sha256"]
	}
	if !wp6IsHex64(digests[false]) || digests[false] == digests[true] {
		t.Fatalf("same raw data_sha256 with a different parsed IsShareSwap must yield different stream_sha256: %v vs %v", digests[false], digests[true])
	}
}

func TestWP6ReceiptBytesIndependentOfTrialLogLocation(t *testing.T) {
	var receipts [][]byte
	for _, dir := range []string{t.TempDir(), filepath.Join(t.TempDir(), "nested", "elsewhere")} {
		v, err := Judge(TrialRequest{
			HypothesisID:    "H_WP6_LOCATION",
			PreregSHA256:    strings.Repeat("e", 64),
			DataSHA256:      strings.Repeat("d", 64),
			TrialLog:        scratchTestLog(t, filepath.Join(dir, "trials.jsonl")),
			Date:            "2026-12-22",
			Stream:          buildSyntheticEdgeStream(2024),
			StrategyFactory: func() engine.Strategy { return &multiTradeStrat{} },
			Config:          defaultCourtTestConfig(),
		})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := MarshalVerdictJSON(v)
		if err != nil {
			t.Fatal(err)
		}
		receipts = append(receipts, raw)
	}
	if !bytes.Equal(receipts[0], receipts[1]) {
		t.Fatalf("identical trials in fresh logs at different paths must produce byte-identical receipts:\n%s\n---\n%s", receipts[0], receipts[1])
	}
}
