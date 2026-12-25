package report

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/court"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type testHoldStrat struct {
	id   spec.InstrumentID
	qty  fixed.Int128
	step int
	name string
}

func (s *testHoldStrat) OnFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}

func (s *testHoldStrat) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}

func (s *testHoldStrat) Ready() bool { return true }

func (s *testHoldStrat) CanonicalSpec() string { return s.name }

func (s *testHoldStrat) Snapshot() ([]byte, error) { return nil, nil }

func (s *testHoldStrat) Restore([]byte) error { return nil }

func (s *testHoldStrat) OnDecision(_ int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	if _, _, ok := view.MarkPrice(s.id); !ok {
		return nil, nil
	}
	s.step++
	realm := view.DefaultRealm()
	if s.step == 1 {
		return []runtime.Intent{{
			IntentID:     fmt.Sprintf("%s-buy-1", s.name),
			Action:       runtime.IntentSubmit,
			Realm:        realm,
			InstrumentID: s.id,
			Side:         spec.SideBuy,
			OrderType:    spec.OrderMarket,
			TIF:          spec.TIFDay,
			Qty:          s.qty,
		}}, nil
	}
	if s.step == 30 {
		pos := view.Position(realm, s.id).NetQty
		if pos.IsZero() {
			return nil, nil
		}
		return []runtime.Intent{{
			IntentID:     fmt.Sprintf("%s-sell-1", s.name),
			Action:       runtime.IntentSubmit,
			Realm:        realm,
			InstrumentID: s.id,
			Side:         spec.SideSell,
			OrderType:    spec.OrderMarket,
			TIF:          spec.TIFDay,
			Qty:          pos,
			ReduceOnly:   true,
		}}, nil
	}
	return nil, nil
}

func mustInt128(v int64) fixed.Int128 {
	q, err := fixed.Int128FromInt(v)
	if err != nil {
		panic(err)
	}
	return q
}

func buildTestReportDataset(t *testing.T) (forward.FactIteratorFactory, *spec.Registry, spec.InstrumentID, spec.Realm) {
	t.Helper()
	reg, err := spec.LoadRegistry("../../spec/markets")
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	cal, err := spec.CalendarByName("KRX")
	if err != nil {
		t.Fatal(err)
	}
	etfID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: "069500"}
	interner := spec.NewMutableInternerFrom(nil)
	etfKey := interner.Intern(etfID, spec.BoardETF)

	var facts []timeline.Fact
	d := timeline.MakeDate(2024, time.January, 2)
	px := int64(30_000)
	var seq uint64 = 1
	for range 45 {
		d = cal.NextOrSameTradingDay(d)
		closeUs := cal.SessionCloseMicros(d)
		ts := timeline.Timestamps{SourceEvent: closeUs, SourceAvailable: closeUs, LocalReceived: closeUs, IngestSeq: seq}
		seq++
		facts = append(facts, timeline.NewBarFact(ts, etfKey, timeline.BarPayload{
			Symbol:    etfID.NativeSymbol,
			Date:      d,
			Open:      mustInt128(px),
			High:      mustInt128(px + 300),
			Low:       mustInt128(px - 100),
			Close:     mustInt128(px + 200),
			PrevClose: mustInt128(px),
			Volume:    mustInt128(1_000_000),
			Flags:     timeline.FactFlagBarVerifiedRaw,
		}))
		facts = append(facts, timeline.NewSeriesFact(timeline.Timestamps{
			SourceEvent: closeUs, SourceAvailable: closeUs, LocalReceived: closeUs, IngestSeq: seq,
		}, 0, timeline.SeriesPayload{
			Date:        d,
			Series:      "KOSPI200",
			Symbol:      "KOSPI200",
			Unit:        timeline.UnitINDEX,
			Value:       mustInt128(px / 100),
			AvailableTs: closeUs,
		}))
		seq++
		px += 150
		d = d.AddDays(1)
	}
	meta := forward.ManifestMeta{
		ManifestSHA256:         strings.Repeat("a", 64),
		Split:                  "dev",
		AssetClass:             spec.AssetKRXEquity,
		BarInterval:            "1d",
		Interner:               interner,
		PresentKinds:           []timeline.FactKind{timeline.FactBar, timeline.FactSeries},
		SeriesIDs:              []string{"KOSPI200"},
		TradableInstrumentKeys: []uint32{etfKey},
		MinAvailUs:             facts[0].TS.SourceAvailable,
		MaxAvailUs:             facts[len(facts)-1].TS.SourceAvailable,
	}
	realm := spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDKRX, AccountID: "default"}
	return forward.NewMemoryFactIteratorFactory(facts, meta), reg, etfID, realm
}

func TestRenderInternalHTMLAndWriteFilesOffline(t *testing.T) {
	factory, reg, etfID, realm := buildTestReportDataset(t)
	initCap := map[spec.Realm]map[spec.AssetID]fixed.Int128{
		realm: {spec.AssetKRW: mustInt128(100_000_000)},
	}
	verdict, err := court.Judge(context.Background(), court.TrialRequest{
		Track:              court.TrackBetaAudit,
		HypothesisID:       "hyp_tearsheet",
		StrategyID:         "stub_hold",
		StrategyFactory:    func() runtime.Strategy { return &testHoldStrat{id: etfID, qty: mustInt128(500), name: "stub_hold"} },
		Registry:           reg,
		FactFactory:        factory,
		DevManifestPath:    "dev/manifest.json",
		AssetClass:         spec.AssetKRXEquity,
		DefaultRealm:       realm,
		InitialCapital:     initCap,
		ReportingCurrency:  spec.AssetKRW,
		EvalReturnInterval: spec.ReturnInterval1D,
		BenchmarkID:        etfID,
	})
	if err != nil {
		t.Fatalf("court.Judge: %v", err)
	}
	bench, err := ExtractBenchmarkCurve(BenchmarkCurveRequest{
		Factory:      factory,
		ManifestPath: "dev/manifest.json",
		BenchmarkID:  etfID,
		Interval:     spec.ReturnInterval1D,
	})
	if err != nil {
		t.Fatalf("ExtractBenchmarkCurve: %v", err)
	}
	if len(bench) < 2 {
		t.Fatalf("expected benchmark points, got %d", len(bench))
	}

	outPath := filepath.Join(t.TempDir(), "nested", "tearsheet.html")
	if err := VerifyWritablePath(outPath); err != nil {
		t.Fatalf("VerifyWritablePath: %v", err)
	}
	if err := WriteInternalHTMLFile(outPath, verdict, verdict.DevEquityCurve, bench); err != nil {
		t.Fatalf("WriteInternalHTMLFile: %v", err)
	}
	htmlBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	html := string(htmlBytes)
	if strings.Contains(html, "ZgotmplZ") {
		t.Fatal("HTML tearsheet contains values blocked by html/template")
	}
	if strings.Contains(html, "http://") || strings.Contains(html, "https://") || strings.Contains(html, "<script") {
		t.Fatalf("HTML tearsheet must be 100%% offline with zero external links/scripts")
	}
	for _, want := range []string{
		"stub_hold", "AUDIT_PASS", "<svg", "Underwater Drawdown",
		"Monthly Returns Heatmap", "Top-1 Outlier Attribution", "Epistemic Court Propositions",
		"Benchmark Attribution",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("tearsheet missing %q", want)
		}
	}

	nilCurveHTML, err := RenderInternalHTML(verdict, nil, nil)
	if err != nil {
		t.Fatalf("RenderInternalHTML nil curve: %v", err)
	}
	if !strings.Contains(string(nilCurveHTML), "No equity curve data available") {
		t.Fatal("expected graceful fallback when devCurve is empty")
	}
}

func TestExtractBenchmarkCurveSeriesAndErrors(t *testing.T) {
	factory, _, _, _ := buildTestReportDataset(t)
	seriesID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "KOSPI200"}
	pts, err := ExtractBenchmarkCurve(BenchmarkCurveRequest{
		Factory:      factory,
		ManifestPath: "dev/manifest.json",
		BenchmarkID:  seriesID,
	})
	if err != nil {
		t.Fatalf("ExtractBenchmarkCurve series: %v", err)
	}
	if len(pts) < 40 {
		t.Fatalf("expected >= 40 series points, got %d", len(pts))
	}

	emptyPts, err := ExtractBenchmarkCurve(BenchmarkCurveRequest{
		Factory:      factory,
		ManifestPath: "dev/manifest.json",
	})
	if err != nil || len(emptyPts) != 0 {
		t.Fatalf("empty BenchmarkID got (%d, %v), want (0, nil)", len(emptyPts), err)
	}

	if _, err := ExtractBenchmarkCurve(BenchmarkCurveRequest{}); !errors.Is(err, ErrInvalidReportInput) {
		t.Fatalf("nil factory err=%v, want ErrInvalidReportInput", err)
	}
	if _, err := ExtractBenchmarkCurve(BenchmarkCurveRequest{
		Factory:      factory,
		ManifestPath: "dev/manifest.json",
		BenchmarkID:  seriesID,
		Interval:     spec.ReturnInterval1H,
	}); !errors.Is(err, ErrInvalidReportInput) {
		t.Fatalf("1h on KRX err=%v, want ErrInvalidReportInput", err)
	}
}

func TestRunCompareRefusesCanonicalLogAndRendersHTML(t *testing.T) {
	factory, reg, etfID, realm := buildTestReportDataset(t)
	initCap := map[spec.Realm]map[spec.AssetID]fixed.Int128{
		realm: {spec.AssetKRW: mustInt128(100_000_000)},
	}
	canonLog, err := court.CanonicalTrialLog("../../research/prereg/trials.jsonl")
	if err != nil {
		t.Fatalf("CanonicalTrialLog: %v", err)
	}
	_, err = RunCompare(context.Background(), CompareRequest{
		Track:             court.TrackBetaAudit,
		AssetClass:        spec.AssetKRXEquity,
		Registry:          reg,
		FactFactory:       factory,
		DevManifestPath:   "dev/manifest.json",
		DefaultRealm:      realm,
		InitialCapital:    initCap,
		ReportingCurrency: spec.AssetKRW,
		TrialLog:          canonLog,
		Candidates: []CompareCandidate{{
			StrategyID:      "s1",
			StrategyFactory: func() runtime.Strategy { return &testHoldStrat{id: etfID, qty: mustInt128(100), name: "s1"} },
		}},
	})
	if !errors.Is(err, ErrCompareHoldoutForbidden) {
		t.Fatalf("expected ErrCompareHoldoutForbidden, got %v", err)
	}

	scratch, err := court.ScratchTrialLog(filepath.Join(t.TempDir(), "scratch_trials.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := RunCompare(context.Background(), CompareRequest{
		Track:              court.TrackBetaAudit,
		AssetClass:         spec.AssetKRXEquity,
		Registry:           reg,
		FactFactory:        factory,
		DevManifestPath:    "dev/manifest.json",
		DefaultRealm:       realm,
		InitialCapital:     initCap,
		ReportingCurrency:  spec.AssetKRW,
		EvalReturnInterval: spec.ReturnInterval1D,
		BenchmarkID:        etfID,
		TrialLog:           scratch,
		Candidates: []CompareCandidate{
			{
				CLIKey:          "small_pos",
				StrategyID:      "small_pos",
				StrategyFactory: func() runtime.Strategy { return &testHoldStrat{id: etfID, qty: mustInt128(100), name: "small_pos"} },
			},
			{
				CLIKey:          "large_pos",
				StrategyID:      "large_pos",
				StrategyFactory: func() runtime.Strategy { return &testHoldStrat{id: etfID, qty: mustInt128(800), name: "large_pos"} },
			},
		},
	})
	if err != nil {
		t.Fatalf("RunCompare: %v", err)
	}
	if len(rep.Rows) != 2 || rep.Rows[0].Rank != 1 || rep.Rows[1].Rank != 2 {
		t.Fatalf("unexpected rows: %+v", rep.Rows)
	}
	table := FormatCompareTable(rep)
	if !strings.Contains(table, "small_pos") || !strings.Contains(table, "large_pos") {
		t.Fatalf("table missing strategy ids:\n%s", table)
	}
	outPath := filepath.Join(t.TempDir(), "compare.html")
	if err := WriteCompareHTMLFile(outPath, rep); err != nil {
		t.Fatalf("WriteCompareHTMLFile: %v", err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	if strings.Contains(html, "http://") || strings.Contains(html, "https://") || strings.Contains(html, "<script") {
		t.Fatal("compare HTML must have zero external links/scripts")
	}
	if strings.Contains(html, "ZgotmplZ") {
		t.Fatal("compare HTML contains blocked template values")
	}
}

func TestWriteArtifactFileAndEmptyCompareErrors(t *testing.T) {
	dir := t.TempDir()
	if err := VerifyWritablePath(dir); err == nil {
		t.Fatal("expected error for directory path")
	}
	p := filepath.Join(dir, "sub", "artifact.json")
	payload := []byte(`{"ok":true}`)
	if err := WriteArtifactFile(p, payload); err != nil {
		t.Fatalf("WriteArtifactFile: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("artifact content=%q, want %q", got, payload)
	}
	if err := WriteCompareHTMLFile(filepath.Join(dir, "empty.html"), CompareReport{}); !errors.Is(err, ErrInvalidReportInput) {
		t.Fatalf("empty CompareReport err=%v, want ErrInvalidReportInput", err)
	}
	if err := WriteInternalHTMLFile("", court.Verdict{}, nil, nil); !errors.Is(err, ErrInvalidReportInput) {
		t.Fatalf("empty WriteInternalHTMLFile path err=%v, want ErrInvalidReportInput", err)
	}
	if err := WriteCompareHTMLFile("", CompareReport{Rows: []CompareRow{{StrategyID: "x"}}}); !errors.Is(err, ErrInvalidReportInput) {
		t.Fatalf("empty WriteCompareHTMLFile path err=%v, want ErrInvalidReportInput", err)
	}
}
