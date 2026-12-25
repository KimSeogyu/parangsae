package court

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func requireTrialRowsV2(t *testing.T, trialLog TrialLog, want int) {
	t.Helper()
	log, err := forward.ReadTrialLog(trialLog.path)
	if err != nil || len(log.TrialsV2) != want {
		t.Fatalf("trial log has %d rows, want %d, err=%v", len(log.TrialsV2), want, err)
	}
}

func TestJudgeRefusesAHopelessRequestBeforeItCountsATrial(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)

	emptyMeta := devMeta
	emptyMeta.TradableInstrumentKeys = nil
	fac.addDataset("empty_tradable.manifest.json", devFacts, emptyMeta)

	for name, tweak := range map[string]func(*TrialRequest){
		"no cash": func(r *TrialRequest) {
			r.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{krxTestRealm(): {spec.AssetKRW: fixed.Int128{}}}
		},
		"negative cash": func(r *TrialRequest) {
			r.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{krxTestRealm(): {spec.AssetKRW: mustInt128(-1)}}
		},
		"no tradable instruments": func(r *TrialRequest) {
			r.DevManifestPath = "empty_tradable.manifest.json"
		},
		"missing benchmark": func(r *TrialRequest) {
			r.Track = TrackBetaAudit
			r.BenchmarkID = spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: "999999"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
			if name != "missing benchmark" {
				req.TrialLog = trialLog
				req.PreregPath = preregPathFor(trialLog)
				req.PreregSHA256 = ""
			}
			tweak(&req)
			if v, err := Judge(context.Background(), req); !errors.Is(err, ErrRefusedBeforeTrial) {
				t.Errorf("judged as %q with err=%v, want ErrRefusedBeforeTrial", v.Status, err)
			}
			requireTrialRowsV2(t, trialLog, 0)
		})
	}
}

func TestJudgeCountsAnAuditOnlyWithThreeBenchmarkCloses(t *testing.T) {
	for closes, refused := range map[int]bool{2: true, 3: false} {
		t.Run(strings.Repeat("x", closes), func(t *testing.T) {
			fac, etfID, benchID := buildBetaAuditSyntheticDataset(closes)
			_ = etfID
			scratch := scratchTestLog(t, t.TempDir()+"/scratch.jsonl")
			req := defaultCourtTestRequest(t, fac, "beta.manifest.json")
			req.Track = TrackBetaAudit
			req.TrialLog = scratch
			req.BenchmarkID = benchID
			req.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{krxTestRealm(): {spec.AssetKRW: mustInt128(100_000_000)}}
			_, err := Judge(context.Background(), req)
			if errors.Is(err, ErrRefusedBeforeTrial) != refused || (err != nil) != refused {
				t.Fatalf("%d closes: refused should be %v, got %v", closes, refused, err)
			}
			wantRows := 1
			if refused {
				wantRows = 0
			}
			requireTrialRowsV2(t, scratch, wantRows)
		})
	}
}

func TestJudgeCountsATrialEvenWhenStrategyErrors(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)

	trialLog := canonicalTestLog(t)
	broken := errors.New("strategy broke")
	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.TrialLog = trialLog
	req.PreregPath = preregPathFor(trialLog)
	req.PreregSHA256 = ""
	req.StrategyFactory = func() runtime.Strategy {
		return &funcTestStrat{
			name: "broken",
			fn:   func(int64, runtime.PortfolioView) ([]runtime.Intent, error) { return nil, broken },
		}
	}
	_, err := Judge(context.Background(), req)
	if !errors.Is(err, broken) || errors.Is(err, ErrRefusedBeforeTrial) {
		t.Fatalf("got %v, want strategy error", err)
	}
	requireTrialRowsV2(t, trialLog, 1)
	log, err := forward.ReadTrialLog(trialLog.path)
	if err != nil || log.TrialsV2[0].Status != "DEV_REFUTED" || log.TrialsV2[0].DevSRAnnual != "" {
		t.Fatalf("expected DEV_REFUTED with empty dev_sr_annual, got %+v err=%v", log.TrialsV2, err)
	}
	_ = timeline.FactBar
}
