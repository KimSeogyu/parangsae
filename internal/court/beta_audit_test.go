package court

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func buildBetaAuditSyntheticDataset(sessions int) (*testSplitFactFactory, spec.InstrumentID, spec.InstrumentID) {
	cal, _ := spec.CalendarByName("KRX")
	interner := spec.NewMutableInternerFrom(nil)
	etfID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: "069500"}
	benchID := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketETF, NativeSymbol: "102110"}
	kETF := interner.Intern(etfID, spec.BoardETF)
	kBench := interner.Intern(benchID, spec.BoardETF)

	var facts []timeline.Fact
	seq := uint64(1)
	d := timeline.MakeDate(2024, time.January, 2)
	for i := 0; i < sessions; i++ {
		d = cal.NextOrSameTradingDay(d)
		benchWon := int64(10_000 + i*25 + (i%4)*20)
		etfWon := int64(10_000 + (i/10)*5 + (i%4)*5)
		facts = append(facts, buildKRXBarFact(seq, d, kBench, benchWon, timeline.FactFlagBarVerifiedRaw))
		seq++
		facts = append(facts, buildKRXBarFact(seq, d, kETF, etfWon, timeline.FactFlagBarVerifiedRaw))
		seq++
		d = d.AddDays(1)
	}
	fac := newTestSplitFactFactory()
	fac.addDataset("beta.manifest.json", facts, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d",
		Interner: interner, TradableInstrumentKeys: []uint32{kETF, kBench},
	})
	return fac, etfID, benchID
}

type betaSingleBuyHoldStrat struct {
	etfID  spec.InstrumentID
	bought bool
}

func (s *betaSingleBuyHoldStrat) OnFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *betaSingleBuyHoldStrat) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *betaSingleBuyHoldStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	if s.bought {
		return nil, nil
	}
	if _, _, ok := view.MarkPrice(s.etfID); !ok {
		return nil, nil
	}
	s.bought = true
	return []runtime.Intent{{
		IntentID: "buy-069500-" + strconv.FormatInt(availUs, 10), Action: runtime.IntentSubmit,
		Realm: view.DefaultRealm(), InstrumentID: s.etfID, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay,
		Qty: mustInt128(9000),
	}}, nil
}
func (s *betaSingleBuyHoldStrat) Ready() bool           { return true }
func (s *betaSingleBuyHoldStrat) CanonicalSpec() string { return "beta_single_buy_hold" }
func (s *betaSingleBuyHoldStrat) Snapshot() ([]byte, error) {
	return json.Marshal(s.bought)
}
func (s *betaSingleBuyHoldStrat) Restore(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, &s.bought)
}

func krxETFBuyHoldRequest(t *testing.T, track string, policy spec.LiquidityPolicy) TrialRequest {
	t.Helper()
	fac, etfID, benchID := buildBetaAuditSyntheticDataset(40)
	_ = benchID
	req := defaultCourtTestRequest(t, fac, "beta.manifest.json")
	req.Track = track
	req.HypothesisID = "H_BETA_BENCH"
	req.StrategyID = "beta_single_buy_hold"
	req.LiquidityPolicy = policy
	req.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{krxTestRealm(): {spec.AssetKRW: mustInt128(100_000_000)}}
	req.StrategyFactory = func() runtime.Strategy { return &betaSingleBuyHoldStrat{etfID: etfID} }
	return req
}

func TestBetaAuditPassWithBenchmarkAndAutoLiquidityPolicy(t *testing.T) {
	fac, etfID, benchID := buildBetaAuditSyntheticDataset(40)
	req := defaultCourtTestRequest(t, fac, "beta.manifest.json")
	req.Track = TrackBetaAudit
	req.HypothesisID = "H_BETA_BENCH"
	req.StrategyID = "beta_single_buy_hold"
	req.LiquidityPolicy = spec.LiquidityAuto
	req.BenchmarkID = benchID
	req.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{krxTestRealm(): {spec.AssetKRW: mustInt128(100_000_000)}}
	req.StrategyFactory = func() runtime.Strategy { return &betaSingleBuyHoldStrat{etfID: etfID} }

	auditVerdict, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatalf("Judge beta audit error: %v", err)
	}
	if auditVerdict.Status != StatusAuditPass {
		t.Fatalf("expected StatusAuditPass, got:\n%s", FormatVerdict(auditVerdict))
	}
	if auditVerdict.Receipt.Payload.LiquidityPolicy != spec.LiquidityETFLP {
		t.Fatalf("auto liquidity policy on KRX ETF should resolve to etf_lp, got %q", auditVerdict.Receipt.Payload.LiquidityPolicy)
	}
	if auditVerdict.AuditMetrics == nil {
		t.Fatalf("AuditMetrics is nil")
	}
	am := auditVerdict.AuditMetrics
	if am.RejectedCount != 0 || am.BenchmarkSymbol != benchID.String() {
		t.Fatalf("unexpected audit metrics: %+v", am)
	}
	rawSR, _ := strconv.ParseFloat(am.RawAnnualSharpe, 64)
	exSR, _ := strconv.ParseFloat(am.ExcessAnnualSharpe, 64)
	if rawSR <= 0 || exSR >= rawSR {
		t.Fatalf("expected RawAnnualSharpe > ExcessAnnualSharpe, got %+v", am)
	}

	rawAudit, err := MarshalVerdictJSON(auditVerdict)
	if err != nil {
		t.Fatal(err)
	}
	_, kr := testKeyringAndSigner(t)
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(rawAudit, forward.ExpectedCodeVersions{
		Court: forward.CourtCodeVersion, Strategy: req.StrategyCodeSHA256,
	}, ""); !errors.Is(err, forward.ErrInvalidReceipt) {
		t.Fatalf("Verify must reject AUDIT_PASS receipt, got %v", err)
	}

	alphaReq := req
	alphaReq.Track = TrackAlpha
	alphaReq.BenchmarkID = spec.InstrumentID{}
	alphaVerdict, err := Judge(context.Background(), alphaReq)
	if err != nil {
		t.Fatalf("Judge alpha error: %v", err)
	}
	if alphaVerdict.Status != StatusRefuted || alphaVerdict.Receipt.Payload.LiquidityPolicy != spec.LiquidityVolumeCap || alphaVerdict.AuditMetrics != nil {
		t.Fatalf("Alpha court must refute, resolve auto->volume_cap and keep AuditMetrics nil, got status=%s lp=%s", alphaVerdict.Status, alphaVerdict.Receipt.Payload.LiquidityPolicy)
	}
}

func TestBetaAuditRefusalsFailuresAndLogging(t *testing.T) {
	req := krxETFBuyHoldRequest(t, TrackBetaAudit, spec.LiquidityETFLP)
	req.UnlockHoldout = true
	if _, err := Judge(context.Background(), req); !errors.Is(err, ErrBetaAuditHoldoutForbidden) {
		t.Fatalf("expected ErrBetaAuditHoldoutForbidden, got %v", err)
	}

	badTrack := krxETFBuyHoldRequest(t, "unknown", spec.LiquidityETFLP)
	if _, err := Judge(context.Background(), badTrack); !errors.Is(err, ErrInvalidTrack) {
		t.Fatalf("expected ErrInvalidTrack, got %v", err)
	}

	canonical := canonicalTestLog(t)
	canonBeta := krxETFBuyHoldRequest(t, TrackBetaAudit, spec.LiquidityETFLP)
	canonBeta.TrialLog = canonical
	if _, err := Judge(context.Background(), canonBeta); !errors.Is(err, ErrTrialLogNotCanonical) {
		t.Fatalf("beta_audit must refuse canonical trial log, got %v", err)
	}

	var peekNonce atomic.Int64
	fac, etfID, _ := buildBetaAuditSyntheticDataset(20)
	peekReq := defaultCourtTestRequest(t, fac, "beta.manifest.json")
	peekReq.Track = TrackBetaAudit
	peekReq.LiquidityPolicy = spec.LiquidityETFLP
	peekReq.InitialCapital = map[spec.Realm]map[spec.AssetID]fixed.Int128{krxTestRealm(): {spec.AssetKRW: mustInt128(100_000_000)}}
	peekReq.StrategyFactory = func() runtime.Strategy {
		id := peekNonce.Add(1)
		return &funcTestStrat{
			name: "beta_lookahead",
			fn: func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
				if id > 1 {
					return []runtime.Intent{{
						IntentID: "peek-" + strconv.FormatInt(availUs, 10), Action: runtime.IntentSubmit,
						Realm: view.DefaultRealm(), InstrumentID: etfID, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(10),
					}}, nil
				}
				return nil, nil
			},
		}
	}
	peekVerdict, err := Judge(context.Background(), peekReq)
	if err != nil {
		t.Fatalf("Judge lookahead error: %v", err)
	}
	if peekVerdict.Status != StatusAuditFail || peekVerdict.Propositions[0].Passed {
		t.Fatalf("expected StatusAuditFail with P1=false, got:\n%s", FormatVerdict(peekVerdict))
	}

	scratchPath := filepath.Join(t.TempDir(), "scratch_trials.jsonl")
	scratchLog, err := ScratchTrialLog(scratchPath)
	if err != nil {
		t.Fatal(err)
	}
	loggedReq := krxETFBuyHoldRequest(t, TrackBetaAudit, spec.LiquidityETFLP)
	loggedReq.TrialLog = scratchLog
	logged, err := Judge(context.Background(), loggedReq)
	if err != nil {
		t.Fatalf("Judge logged beta audit error: %v", err)
	}
	if logged.Status != StatusAuditPass || logged.Receipt.Payload.CumulativeTrialsM != 1 {
		t.Fatalf("expected logged StatusAuditPass M=1, got status=%s M=%d", logged.Status, logged.Receipt.Payload.CumulativeTrialsM)
	}
	log, err := forward.ReadTrialLog(scratchPath)
	if err != nil || len(log.TrialsV2) != 1 || log.TrialsV2[0].Status != "AUDIT_PASS" || log.TrialsV2[0].LiquidityPolicy != spec.LiquidityETFLP {
		t.Fatalf("unexpected recorded trial row: %+v err=%v", log.TrialsV2, err)
	}
	if count := forward.CountByAssetClass(log, spec.AssetKRXEquity, 100); count != 0 {
		t.Fatalf("AUDIT_PASS must be excluded from CountByAssetClass, got %d", count)
	}
}

func TestAlphaReceiptVerifiesAndRejectsETFLP(t *testing.T) {
	signer, kr := testKeyringAndSigner(t)
	raw, trialLog := wp6ProvenReceiptWithSigner(t, signer, kr)
	var signed forward.SignedReceiptV2
	if err := json.Unmarshal(raw, &signed); err != nil {
		t.Fatal(err)
	}
	if signed.Payload.Track != "alpha" || signed.Payload.AuditMetrics != nil {
		t.Fatalf("unexpected track/audit_metrics in alpha receipt: %+v", signed.Payload)
	}
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	expected := forward.ExpectedCodeVersions{Court: forward.CourtCodeVersion, Strategy: strings.Repeat("a", 64)}
	if _, err := verifier.Verify(raw, expected, trialLog.path); err != nil {
		t.Fatalf("Verifier failed on Alpha PROVEN_VALID receipt: %v", err)
	}
}
