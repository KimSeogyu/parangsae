package court

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type testEd25519Signer struct {
	keyID string
	pub   []byte
	priv  ed25519.PrivateKey
}

func (s *testEd25519Signer) KeyID() string                   { return s.keyID }
func (s *testEd25519Signer) PublicKey() []byte               { return append([]byte(nil), s.pub...) }
func (s *testEd25519Signer) Sign(msg []byte) ([]byte, error) { return ed25519.Sign(s.priv, msg), nil }

func zeroPrefixCheckpoint() *forward.TrialLogCheckpoint {
	return &forward.TrialLogCheckpoint{
		PrefixBytes:  0,
		PrefixSHA256: forward.SHA256Bytes(nil),
	}
}

func testKeyringAndSigner(t *testing.T) (*testEd25519Signer, forward.Keyring) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer := &testEd25519Signer{keyID: "test-key-1", pub: pub, priv: priv}
	kr := forward.Keyring{
		SchemaVersion: 2,
		Keys: []forward.KeyringEntry{{
			KeyID:        "test-key-1",
			PubKeyBase64: base64.StdEncoding.EncodeToString(pub),
			CreatedAt:    "2026-12-01T00:00:00Z",
		}},
	}
	return signer, kr
}

func mustMarshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustMarshalIndentJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func testMarketsRegistry(t *testing.T) *spec.Registry {
	t.Helper()
	reg, err := spec.LoadRegistry("../../spec/markets")
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	return reg
}

func mustInt128(v int64) fixed.Int128 {
	q, err := fixed.Int128FromInt(v)
	if err != nil {
		panic(err)
	}
	return q
}

func krxTestRealm() spec.Realm {
	return spec.Realm{Env: spec.EnvBacktest, VenueID: spec.VenueIDKRX, AccountID: "default"}
}

func preregPathFor(trialLog TrialLog) string {
	if trialLog.path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(trialLog.path), "prereg.md")
}

type manifestDataset struct {
	meta  forward.ManifestMeta
	facts []timeline.Fact
}

type testSplitFactFactory struct {
	mu       sync.Mutex
	datasets map[string]manifestDataset
	closed   bool
}

func newTestSplitFactFactory() *testSplitFactFactory {
	return &testSplitFactFactory{datasets: make(map[string]manifestDataset)}
}

func (f *testSplitFactFactory) addDataset(path string, facts []timeline.Fact, meta forward.ManifestMeta) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make([]timeline.Fact, len(facts))
	copy(cp, facts)
	sort.SliceStable(cp, func(i, j int) bool {
		if cp[i].TS.SourceAvailable != cp[j].TS.SourceAvailable {
			return cp[i].TS.SourceAvailable < cp[j].TS.SourceAvailable
		}
		if pi, pj := timeline.FactKindPriority(cp[i].Kind), timeline.FactKindPriority(cp[j].Kind); pi != pj {
			return pi < pj
		}
		return cp[i].TS.IngestSeq < cp[j].TS.IngestSeq
	})
	if meta.MinAvailUs == 0 && len(cp) > 0 {
		meta.MinAvailUs = cp[0].TS.SourceAvailable
		meta.MaxAvailUs = cp[len(cp)-1].TS.SourceAvailable
	}
	if meta.ManifestSHA256 == "" {
		meta.ManifestSHA256 = forward.SHA256Bytes([]byte(fmt.Sprintf("%s|%s|%d|%d", path, meta.Split, len(cp), meta.MinAvailUs)))
	}
	f.datasets[path] = manifestDataset{meta: meta, facts: cp}
}

func (f *testSplitFactFactory) InspectManifest(manifestPath string) (forward.ManifestMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ds, ok := f.datasets[manifestPath]
	if !ok {
		return forward.ManifestMeta{}, fmt.Errorf("test factory: unknown manifest %q", manifestPath)
	}
	return ds.meta, nil
}

func (f *testSplitFactFactory) Open(manifestPath string, filter forward.RangeFilter) (forward.FactIterator, forward.ManifestMeta, error) {
	f.mu.Lock()
	ds, ok := f.datasets[manifestPath]
	f.mu.Unlock()
	if !ok {
		return nil, forward.ManifestMeta{}, fmt.Errorf("test factory: unknown manifest %q", manifestPath)
	}
	if ds.meta.Split != "" && ds.meta.Split != "dev" {
		return nil, forward.ManifestMeta{}, fmt.Errorf("test factory: cannot open split %q without token", ds.meta.Split)
	}
	return &sliceFactIterator{facts: filterTestFacts(ds.facts, filter)}, ds.meta, nil
}

func (f *testSplitFactFactory) OpenHoldout(token *forward.HoldoutUnlockToken, manifestPath string, filter forward.RangeFilter) (forward.FactIterator, forward.ManifestMeta, error) {
	f.mu.Lock()
	ds, ok := f.datasets[manifestPath]
	f.mu.Unlock()
	if !ok {
		return nil, forward.ManifestMeta{}, fmt.Errorf("test factory: unknown manifest %q", manifestPath)
	}
	if err := token.Consume(ds.meta.ManifestSHA256); err != nil {
		return nil, forward.ManifestMeta{}, err
	}
	return &sliceFactIterator{facts: filterTestFacts(ds.facts, filter)}, ds.meta, nil
}

func (f *testSplitFactFactory) Close() error {
	f.closed = true
	return nil
}

func filterTestFacts(facts []timeline.Fact, filter forward.RangeFilter) []timeline.Fact {
	out := make([]timeline.Fact, 0, len(facts))
	for _, fact := range facts {
		if filter.MinAvailUs > 0 && fact.TS.SourceAvailable < filter.MinAvailUs {
			continue
		}
		if filter.MaxAvailUs > 0 && fact.TS.SourceAvailable > filter.MaxAvailUs {
			continue
		}
		if len(filter.Kinds) > 0 && !slices.Contains(filter.Kinds, fact.Kind) {
			continue
		}
		if len(filter.InstrumentKeys) > 0 && !slices.Contains(filter.InstrumentKeys, fact.InstrumentKey) {
			continue
		}
		out = append(out, fact)
	}
	return out
}

type sliceFactIterator struct {
	facts  []timeline.Fact
	idx    int
	closed bool
}

func (it *sliceFactIterator) Next() (timeline.Fact, bool) {
	if it.closed || it.idx >= len(it.facts) {
		return timeline.Fact{}, false
	}
	f := it.facts[it.idx]
	it.idx++
	return f, true
}
func (*sliceFactIterator) Err() error      { return nil }
func (it *sliceFactIterator) Close() error { it.closed = true; it.facts = nil; return nil }

type multiTradeStrat struct {
	disclosures []spec.InstrumentID
	nextIdx     int
	heldID      spec.InstrumentID
}

func (s *multiTradeStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	f := ev.Value()
	if f.Kind == timeline.FactDisclosure {
		if id, ok := view.InstrumentByKey(f.InstrumentKey); ok {
			s.disclosures = append(s.disclosures, id)
		}
	}
	return nil
}
func (s *multiTradeStrat) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *multiTradeStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	r := view.DefaultRealm()
	if s.heldID.IsZero() && s.nextIdx < len(s.disclosures) {
		id := s.disclosures[s.nextIdx]
		s.nextIdx++
		s.heldID = id
		return []runtime.Intent{{
			IntentID:     fmt.Sprintf("buy-%s-%d", id.NativeSymbol, availUs),
			Action:       runtime.IntentSubmit,
			Realm:        r,
			InstrumentID: id,
			Side:         spec.SideBuy,
			OrderType:    spec.OrderMarket,
			TIF:          spec.TIFDay,
			Qty:          mustInt128(100),
		}}, nil
	}
	if !s.heldID.IsZero() {
		px, _, ok := view.MarkPrice(s.heldID)
		if ok && px.Cmp(mustInt128(11_000)) >= 0 {
			id := s.heldID
			s.heldID = spec.InstrumentID{}
			return []runtime.Intent{{
				IntentID:     fmt.Sprintf("sell-%s-%d", id.NativeSymbol, availUs),
				Action:       runtime.IntentSubmit,
				Realm:        r,
				InstrumentID: id,
				Side:         spec.SideSell,
				OrderType:    spec.OrderMarket,
				TIF:          spec.TIFDay,
				Qty:          mustInt128(100),
			}}, nil
		}
	}
	return nil, nil
}
func (s *multiTradeStrat) Ready() bool           { return true }
func (s *multiTradeStrat) CanonicalSpec() string { return "multi_trade_event" }
func (s *multiTradeStrat) Snapshot() ([]byte, error) {
	return json.Marshal(struct {
		NextIdx int
		HeldID  spec.InstrumentID
		Discs   []spec.InstrumentID
	}{s.nextIdx, s.heldID, s.disclosures})
}
func (s *multiTradeStrat) Restore(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	var p struct {
		NextIdx int
		HeldID  spec.InstrumentID
		Discs   []spec.InstrumentID
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	s.nextIdx, s.heldID, s.disclosures = p.NextIdx, p.HeldID, p.Discs
	return nil
}

type funcTestStrat struct {
	name   string
	onFact func(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error
	fn     func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error)
}

func (s *funcTestStrat) OnFact(ev timeline.Causal[timeline.Fact], view runtime.PortfolioView) error {
	if s.onFact != nil {
		return s.onFact(ev, view)
	}
	return nil
}
func (s *funcTestStrat) OnWarmupFact(timeline.Causal[timeline.Fact], runtime.PortfolioView) error {
	return nil
}
func (s *funcTestStrat) OnDecision(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
	if s.fn != nil {
		return s.fn(availUs, view)
	}
	return nil, nil
}
func (s *funcTestStrat) Ready() bool { return true }
func (s *funcTestStrat) CanonicalSpec() string {
	if s.name == "" {
		return "func_test_strat"
	}
	return s.name
}
func (s *funcTestStrat) Snapshot() ([]byte, error) { return nil, nil }
func (s *funcTestStrat) Restore([]byte) error      { return nil }

func buildKRXBarFact(seq uint64, d timeline.Date, key uint32, px int64, flags uint16) timeline.Fact {
	cal, _ := spec.CalendarByName("KRX")
	closeUs := cal.SessionCloseMicros(d)
	p := mustInt128(px)
	vol := mustInt128(50_000)
	return timeline.NewBarFact(
		timeline.Timestamps{SourceEvent: closeUs, SourceAvailable: closeUs, LocalReceived: closeUs, IngestSeq: seq},
		key,
		timeline.BarPayload{Date: d, Open: p, High: p, Low: p, Close: p, PrevClose: p, Volume: vol, Flags: flags},
	)
}

func buildBuybackDisclosureFact(t *testing.T, seq uint64, d timeline.Date, sym string, key uint32, rcept string) timeline.Fact {
	t.Helper()
	cal, _ := spec.CalendarByName("KRX")
	pd := event.ParsedDisclosure{
		Family:     event.FamilyBuyback,
		RceptNo:    rcept,
		StockCode:  sym,
		ReportName: "주요사항보고서(자기주식취득결정)",
		EventDate:  d,
		Detail: buyback.Doc{
			RceptNo: rcept, RceptDate: d, StockCode: sym, Action: buyback.ActionAcquire, Shares: 1000, AmountKRW: 10_000_000,
		},
	}
	f, err := codec.ToDisclosureFact(pd, key, cal, seq)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func buildSyntheticEdgeDataset(t *testing.T, startYear int, split string) ([]timeline.Fact, forward.ManifestMeta) {
	t.Helper()
	cal, _ := spec.CalendarByName("KRX")
	interner := spec.NewMutableInternerFrom(nil)
	syms := []string{"001010", "001110", "001210", "001310", "001410"}
	var tradableKeys, discKeys []uint32
	for _, sym := range syms {
		id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: sym}
		k := interner.Intern(id, spec.BoardKOSPI)
		tradableKeys = append(tradableKeys, k)
		discKeys = append(discKeys, k)
	}
	var facts []timeline.Fact
	var rcepts []string
	seq := uint64(1)
	cur := timeline.MakeDate(startYear, time.March, 4)
	cycle := []int64{10_000, 10_000, 10_000, 11_500, 11_500, 11_500}
	for c, sym := range syms {
		k := tradableKeys[c]
		for i, px := range cycle {
			cur = cal.NextOrSameTradingDay(cur)
			facts = append(facts, buildKRXBarFact(seq, cur, k, px, timeline.FactFlagBarVerifiedRaw))
			seq++
			if i == 0 {
				rcept := fmt.Sprintf("%04d%02d%02d%06d", cur.Year(), cur.Month(), cur.Day(), seq)
				facts = append(facts, buildBuybackDisclosureFact(t, seq, cur, sym, k, rcept))
				rcepts = append(rcepts, rcept)
				seq++
			}
			cur = cur.AddDays(1)
		}
	}
	meta := forward.ManifestMeta{
		Split:                    split,
		AssetClass:               spec.AssetKRXEquity,
		BarInterval:              "1d",
		Interner:                 interner,
		PresentKinds:             []timeline.FactKind{timeline.FactBar, timeline.FactDisclosure},
		DisclosureRceptNos:       rcepts,
		DisclosureInstrumentKeys: discKeys,
		TradableInstrumentKeys:   tradableKeys,
	}
	if split == "holdout" {
		meta.HoldoutStart = fmt.Sprintf("%04d-01-01", startYear)
		meta.HoldoutEnd = fmt.Sprintf("%04d-12-31", startYear)
	}
	return facts, meta
}

func defaultCourtTestRequest(t *testing.T, fac *testSplitFactFactory, devPath string) TrialRequest {
	t.Helper()
	return TrialRequest{
		Track:               TrackAlpha,
		HypothesisID:        "H_TEST_DEFAULT",
		StrategyID:          "multi_trade_event",
		StrategyCodeSHA256:  strings.Repeat("a", 64),
		StrategyFactory:     func() runtime.Strategy { return &multiTradeStrat{} },
		Registry:            testMarketsRegistry(t),
		FactFactory:         fac,
		DevManifestPath:     devPath,
		AssetClass:          spec.AssetKRXEquity,
		DefaultRealm:        krxTestRealm(),
		InitialCapital:      map[spec.Realm]map[spec.AssetID]fixed.Int128{krxTestRealm(): {spec.AssetKRW: mustInt128(5_000_000)}},
		ReportingCurrency:   spec.AssetKRW,
		EvalReturnInterval:  spec.ReturnInterval1D,
		LiquidityPolicy:     spec.LiquidityVolumeCap,
		MaxParticipationBps: fixed.MustBps(1000),
		PreregSHA256:        strings.Repeat("c", 64),
		TrialLogCheckpoint:  zeroPrefixCheckpoint(),
		Now:                 func() time.Time { return time.Date(2026, time.December, 22, 12, 0, 0, 0, time.UTC) },
	}
}

func TestCourtFourPropositionsDevAndHoldout(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold.manifest.json", holdFacts, holdMeta)

	signer, kr := testKeyringAndSigner(t)
	trialLog := canonicalTestLog(t)

	noHoldoutReq := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	noHoldoutReq.UnlockHoldout = true
	noHoldoutReq.TrialLog = trialLog
	noHoldoutReq.PreregPath = preregPathFor(trialLog)
	noHoldoutReq.PreregSHA256 = ""
	noHoldoutReq.ReceiptSigner = signer
	noHoldoutReq.ReceiptKeyring = &kr
	if _, err := Judge(context.Background(), noHoldoutReq); !errors.Is(err, ErrMissingHoldoutManifest) {
		t.Fatalf("expected ErrMissingHoldoutManifest, got %v", err)
	}

	missingLogReq := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	missingLogReq.UnlockHoldout = true
	missingLogReq.HoldoutManifestPath = "hold.manifest.json"
	missingLogReq.HoldoutStart = "2025-01-01"
	missingLogReq.HoldoutEnd = "2025-12-31"
	missingLogReq.ReceiptSigner = signer
	missingLogReq.ReceiptKeyring = &kr
	if _, err := Judge(context.Background(), missingLogReq); !errors.Is(err, ErrMissingTrialLog) {
		t.Fatalf("expected ErrMissingTrialLog without a TrialLog, got %v", err)
	}

	devReq := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	devReq.TrialLog = trialLog
	devReq.PreregPath = preregPathFor(trialLog)
	devReq.PreregSHA256 = ""
	devOnly, err := Judge(context.Background(), devReq)
	if err != nil {
		t.Fatalf("dev Judge error: %v", err)
	}
	if devOnly.Receipt.Payload.StrategyID != "multi_trade_event" {
		t.Fatalf("unexpected StrategyID: %q", devOnly.Receipt.Payload.StrategyID)
	}
	if devOnly.Receipt.Payload.CumulativeTrialsM != 1 {
		t.Fatalf("expected M=1 on first trial, got %d", devOnly.Receipt.Payload.CumulativeTrialsM)
	}
	if devOnly.HoldoutMetrics != nil {
		t.Fatalf("dev-only verdict must leave HoldoutMetrics nil")
	}
	if devOnly.Status != StatusDevPass || !devOnly.Propositions[0].Passed || !devOnly.Propositions[1].Passed || !devOnly.Propositions[2].Passed || devOnly.Propositions[3].Passed {
		t.Fatalf("dev-only must be DEV_PASS: pass P1..P3 and keep P4 FALSE until holdout:\n%s", FormatVerdict(devOnly))
	}

	fullReq := devReq
	fullReq.UnlockHoldout = true
	fullReq.HoldoutManifestPath = "hold.manifest.json"
	fullReq.HoldoutStart = "2025-01-01"
	fullReq.HoldoutEnd = "2025-12-31"
	fullReq.ReceiptSigner = signer
	fullReq.ReceiptKeyring = &kr
	fullReq.TrialLogCheckpoint = zeroPrefixCheckpoint()
	full, err := Judge(context.Background(), fullReq)
	if err != nil {
		t.Fatalf("holdout Judge error: %v", err)
	}
	if full.Status != StatusProvenValid {
		t.Fatalf("expected PROVEN_VALID with holdout:\n%s", FormatVerdict(full))
	}
	if full.Receipt.Payload.CumulativeTrialsM != 2 {
		t.Fatalf("expected M to increment by 1 to 2, got %d", full.Receipt.Payload.CumulativeTrialsM)
	}
	if full.HoldoutMetrics == nil || full.HoldoutMetrics.FillCount == 0 {
		t.Fatalf("expected evaluated HoldoutMetrics, got %+v", full.HoldoutMetrics)
	}
	if !strings.Contains(FormatVerdict(full), "VERDICT: PROVEN_VALID") {
		t.Fatalf("unexpected formatted verdict")
	}

	rawJSON, err := MarshalVerdictJSON(full)
	if err != nil {
		t.Fatalf("MarshalVerdictJSON failed: %v", err)
	}
	verifier, err := forward.NewReceiptVerifier(kr, *zeroPrefixCheckpoint())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(rawJSON, forward.ExpectedCodeVersions{
		Court:     forward.CourtCodeVersion,
		Strategy:  fullReq.StrategyCodeSHA256,
		AssetSpec: full.Receipt.Payload.AssetSpecCodeSHA256,
	}, trialLog.path); err != nil {
		t.Fatalf("ReceiptVerifier rejected PROVEN_VALID signed receipt: %v", err)
	}
	if _, err := MarshalVerdictJSON(Verdict{Status: StatusRefuted}); !errors.Is(err, ErrMissingReceipt) {
		t.Fatalf("expected ErrMissingReceipt for nil Receipt, got %v", err)
	}
}

func TestP1CausalityMutationsAcrossAllFactKinds(t *testing.T) {
	d := timeline.MakeDate(2024, time.May, 2)
	cal, _ := spec.CalendarByName("KRX")
	ts := timeline.Timestamps{SourceEvent: cal.SessionCloseMicros(d), SourceAvailable: cal.SessionCloseMicros(d), LocalReceived: cal.SessionCloseMicros(d), IngestSeq: 1}

	barFact := buildKRXBarFact(1, d, 1, 10_000, timeline.FactFlagBarVerifiedRaw)
	mutBarFact, err := mutateFutureFact(barFact)
	if err != nil {
		t.Fatal(err)
	}
	origBar, _ := barFact.Bar()
	mutBar, _ := mutBarFact.Bar()
	if mutBar.Open.Cmp(origBar.Open) == 0 || mutBar.Close.Cmp(origBar.Close) == 0 || mutBar.Volume.Cmp(origBar.Volume) == 0 || mutBar.Flags == origBar.Flags {
		t.Fatalf("bar mutation failed: orig=%+v mut=%+v", origBar, mutBar)
	}

	discFact := buildBuybackDisclosureFact(t, 2, d, "005930", 1, "20240502000001")
	mutDiscFact, err := mutateFutureFact(discFact)
	if err != nil {
		t.Fatal(err)
	}
	origJSON, _ := discFact.DisclosureJSON()
	mutJSON, _ := mutDiscFact.DisclosureJSON()
	if string(origJSON) == string(mutJSON) {
		t.Fatalf("disclosure mutation produced identical JSON")
	}

	fundFact := timeline.NewFundingRateFact(ts, 1, mustInt128(1), fixed.Int128{})
	mutFundFact, err := mutateFutureFact(fundFact)
	if err != nil {
		t.Fatal(err)
	}
	r0, _, _ := fundFact.FundingRate()
	r1, _, _ := mutFundFact.FundingRate()
	if r0.Cmp(r1) == 0 {
		t.Fatalf("funding rate mutation failed")
	}

	miFact := timeline.NewMarkIndexFact(ts, 1, timeline.MarkIndexPayload{Mark: mustInt128(100), Index: mustInt128(100), UnderlyingRefClose: mustInt128(100)})
	mutMiFact, err := mutateFutureFact(miFact)
	if err != nil {
		t.Fatal(err)
	}
	m0, _ := miFact.MarkIndex()
	m1, _ := mutMiFact.MarkIndex()
	if m0.Mark.Cmp(m1.Mark) == 0 || m0.Index.Cmp(m1.Index) == 0 || m0.UnderlyingRefClose.Cmp(m1.UnderlyingRefClose) == 0 {
		t.Fatalf("mark index mutation failed")
	}

	fxFact := timeline.NewFXRateFact(ts, 1, mustInt128(1300))
	mutFxFact, err := mutateFutureFact(fxFact)
	if err != nil {
		t.Fatal(err)
	}
	fx0, _ := fxFact.FXRate()
	fx1, _ := mutFxFact.FXRate()
	if fx0.Cmp(fx1) == 0 {
		t.Fatalf("fx rate mutation failed")
	}

	usFact := timeline.NewUniverseStatusFact(ts, 1, timeline.UniverseListed)
	mutUsFact, err := mutateFutureFact(usFact)
	if err != nil {
		t.Fatal(err)
	}
	u0, _ := usFact.UniverseStatus()
	u1, _ := mutUsFact.UniverseStatus()
	if u0 == u1 {
		t.Fatalf("universe status mutation failed")
	}

	serFact := timeline.NewSeriesFact(ts, 1, timeline.SeriesPayload{
		Date: d, Series: "VKOSPI", Unit: timeline.UnitINDEX, Value: mustInt128(20), RevisionID: "r1", AvailableTs: ts.SourceAvailable,
	})
	mutSerFact, err := mutateFutureFact(serFact)
	if err != nil {
		t.Fatal(err)
	}
	s0, _ := serFact.SeriesMeta()
	s1, _ := mutSerFact.SeriesMeta()
	if s0.Value.Cmp(s1.Value) == 0 || s0.RevisionID == s1.RevisionID || s0.Date == s1.Date || s0.Unit != s1.Unit {
		t.Fatalf("series mutation failed: orig=%+v mut=%+v", s0, s1)
	}

	caFact := timeline.NewCorpActionFact(ts, 1, timeline.CorpActionPayload{Kind: timeline.CorpActionSplit, Num: 2, Den: 1})
	mutCaFact, err := mutateFutureFact(caFact)
	if err != nil {
		t.Fatal(err)
	}
	ca1, ok := mutCaFact.CorpActionData()
	if !ok || ca1.Kind != timeline.CorpActionCashDividend || ca1.Num != 0 || ca1.Den != 0 || ca1.CashPerShare.Sign() <= 0 || ca1.EntitlementInstrumentID != "" {
		t.Fatalf("corp action mutation produced invalid cash dividend: %+v", ca1)
	}
}

func TestP1CausalityDetectsFutureLookahead(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)

	var sharedPeak atomic.Int64
	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.StrategyFactory = func() runtime.Strategy {
		var sawHigh bool
		return &funcTestStrat{
			name: "leaky_peeker",
			onFact: func(ev timeline.Causal[timeline.Fact], _ runtime.PortfolioView) error {
				if b, ok := ev.Value().Bar(); ok && b.Close.Cmp(mustInt128(11_500)) == 0 {
					sharedPeak.Store(1)
					sawHigh = true
				}
				return nil
			},
			fn: func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
				if !sawHigh && sharedPeak.Load() == 1 {
					id, _ := view.InstrumentByKey(1)
					return []runtime.Intent{{
						IntentID: fmt.Sprintf("peek-%d", availUs), Action: runtime.IntentSubmit,
						Realm: view.DefaultRealm(), InstrumentID: id, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(10),
					}}, nil
				}
				return nil, nil
			},
		}
	}
	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != StatusRefuted || v.Propositions[0].Passed {
		t.Fatalf("expected P1 refutation on lookahead strategy:\n%s", FormatVerdict(v))
	}
}

func TestP2RejectsUnverifiedMarkOnHeldPosition(t *testing.T) {
	fac := newTestSplitFactFactory()
	cal, _ := spec.CalendarByName("KRX")
	interner := spec.NewMutableInternerFrom(nil)
	id := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	k := interner.Intern(id, spec.BoardKOSPI)
	d1 := timeline.MakeDate(2024, time.March, 4)
	d2 := cal.NextOrSameTradingDay(d1.AddDays(1))
	d3 := cal.NextOrSameTradingDay(d2.AddDays(1))
	facts := []timeline.Fact{
		buildKRXBarFact(1, d1, k, 10_000, timeline.FactFlagBarVerifiedRaw),
		buildKRXBarFact(2, d2, k, 10_000, timeline.FactFlagBarVerifiedRaw),
		buildKRXBarFact(3, d3, k, 10_000, 0),
	}
	fac.addDataset("dev.manifest.json", facts, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d",
		Interner: interner, TradableInstrumentKeys: []uint32{k},
	})
	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.StrategyFactory = func() runtime.Strategy {
		bought := false
		return &funcTestStrat{
			name: "hold_unverified",
			fn: func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
				if bought {
					return nil, nil
				}
				bought = true
				return []runtime.Intent{{
					IntentID: fmt.Sprintf("b-%d", availUs), Action: runtime.IntentSubmit,
					Realm: view.DefaultRealm(), InstrumentID: id, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(10),
				}}, nil
			},
		}
	}
	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != StatusRefuted || v.Propositions[1].Passed || !strings.Contains(v.Propositions[1].Summary, "unverified") {
		t.Fatalf("expected P2 refutation on unverified terminal mark, got:\n%s", FormatVerdict(v))
	}
}

func TestP3DropTop1RefutesSingleUnderlyingWinner(t *testing.T) {
	fac := newTestSplitFactFactory()
	cal, _ := spec.CalendarByName("KRX")
	interner := spec.NewMutableInternerFrom(nil)
	idA := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "001010"}
	idB := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "001110"}
	kA := interner.Intern(idA, spec.BoardKOSPI)
	kB := interner.Intern(idB, spec.BoardKOSPI)

	var facts []timeline.Fact
	seq := uint64(1)
	d := timeline.MakeDate(2024, time.March, 4)
	var days []timeline.Date
	for len(days) < 10 {
		d = cal.NextOrSameTradingDay(d)
		days = append(days, d)
		pxA := int64(10_000)
		if len(days) >= 4 {
			pxA = 15_000
		}
		facts = append(facts, buildKRXBarFact(seq, d, kA, pxA, timeline.FactFlagBarVerifiedRaw))
		seq++
		facts = append(facts, buildKRXBarFact(seq, d, kB, 10_000, timeline.FactFlagBarVerifiedRaw))
		seq++
		d = d.AddDays(1)
	}
	fac.addDataset("dev.manifest.json", facts, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d",
		Interner: interner, TradableInstrumentKeys: []uint32{kA, kB},
	})

	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.StrategyFactory = func() runtime.Strategy {
		step := 0
		return &funcTestStrat{
			name: "single_winner",
			fn: func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
				step++
				if step == 1 {
					return []runtime.Intent{{
						IntentID: "buy-a", Action: runtime.IntentSubmit, Realm: view.DefaultRealm(),
						InstrumentID: idA, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(100),
					}}, nil
				}
				if step == 4 {
					return []runtime.Intent{{
						IntentID: "sell-a", Action: runtime.IntentSubmit, Realm: view.DefaultRealm(),
						InstrumentID: idA, Side: spec.SideSell, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(100),
					}}, nil
				}
				return nil, nil
			},
		}
	}
	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != StatusRefuted || v.Propositions[2].Passed {
		t.Fatalf("single underlying winner must fail P3 drop-top-1:\n%s", FormatVerdict(v))
	}
}

func TestP4RefusesUSEquityHoldoutAndSplitsByAssetClass(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold.manifest.json", holdFacts, holdMeta)

	signer, kr := testKeyringAndSigner(t)
	trialLog := canonicalTestLog(t)

	usReq := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	usReq.AssetClass = spec.AssetUSEquity
	usReq.UnlockHoldout = true
	usReq.HoldoutManifestPath = "hold.manifest.json"
	usReq.HoldoutStart = "2025-01-01"
	usReq.HoldoutEnd = "2025-12-31"
	usReq.TrialLog = trialLog
	usReq.PreregPath = preregPathFor(trialLog)
	usReq.PreregSHA256 = ""
	usReq.ReceiptSigner = signer
	usReq.ReceiptKeyring = &kr
	if _, err := Judge(context.Background(), usReq); !errors.Is(err, ErrUSEquityHoldoutForbidden) {
		t.Fatalf("expected ErrUSEquityHoldoutForbidden, got %v", err)
	}
}

func TestP3DropTop1ExcludesFXFromUnderlyingCountAndHHI(t *testing.T) {
	res := runtime.RunResult{
		UnderlyingPnL: map[string]runtime.UnderlyingPnL{
			"FX:KRW/USD": {UnderlyingCode: "FX:KRW/USD", RealizedNetPnL: mustInt128(50_000)},
			"005930":     {UnderlyingCode: "005930", RealizedNetPnL: mustInt128(100_000)},
		},
	}
	_, fail := checkDropTop1Outlier(res, mustInt128(150_000))
	if fail.summary == "" {
		t.Fatalf("expected P3 drop-top-1 to fail when only 1 non-FX underlying exists")
	}
	if hhi := computeNonFXPnLHHI(res.UnderlyingPnL); math.Abs(hhi-1.0) > 1e-9 {
		t.Fatalf("FX: must be excluded from non-FX HHI, got %.6f want 1.0", hhi)
	}
	res.UnderlyingPnL["000660"] = runtime.UnderlyingPnL{UnderlyingCode: "000660", RealizedNetPnL: mustInt128(100_000)}
	if hhi := computeNonFXPnLHHI(res.UnderlyingPnL); math.Abs(hhi-0.5) > 1e-9 {
		t.Fatalf("equal 2 non-FX underlyings HHI=%.6f want 0.5", hhi)
	}
}

func TestP1MutatedCorpActionReplaySucceedsInLedger(t *testing.T) {
	cal, _ := spec.CalendarByName("KRX")
	interner := spec.NewMutableInternerFrom(nil)
	idA := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	idB := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "000660"}
	kA := interner.Intern(idA, spec.BoardKOSPI)
	kB := interner.Intern(idB, spec.BoardKOSPI)

	var facts []timeline.Fact
	seq := uint64(1)
	d := timeline.MakeDate(2024, time.March, 4)
	for i := 0; i < 8; i++ {
		d = cal.NextOrSameTradingDay(d)
		tsUs := cal.SessionCloseMicros(d)
		pxA := int64(20_000)
		if i >= 4 {
			pxA = 10_000
		}
		if i == 4 {
			ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs, IngestSeq: seq}
			facts = append(facts, timeline.NewCorpActionFact(ts, kA, timeline.CorpActionPayload{Kind: timeline.CorpActionSplit, Num: 2, Den: 1}))
			seq++
		}
		facts = append(facts, buildKRXBarFact(seq, d, kA, pxA, timeline.FactFlagBarVerifiedRaw))
		seq++
		facts = append(facts, buildKRXBarFact(seq, d, kB, 50_000+int64(i)*200, timeline.FactFlagBarVerifiedRaw))
		seq++
		d = d.AddDays(1)
	}
	fac := newTestSplitFactFactory()
	fac.addDataset("dev.manifest.json", facts, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d",
		Interner: interner, TradableInstrumentKeys: []uint32{kA, kB},
		PresentKinds: []timeline.FactKind{timeline.FactBar, timeline.FactCorpAction},
	})
	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.StrategyFactory = func() runtime.Strategy {
		bought := false
		return &funcTestStrat{
			name: "hold_through_split",
			fn: func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
				if bought {
					return nil, nil
				}
				bought = true
				return []runtime.Intent{{
					IntentID: fmt.Sprintf("b-%d", availUs), Action: runtime.IntentSubmit,
					Realm: view.DefaultRealm(), InstrumentID: idA, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(10),
				}}, nil
			},
		}
	}
	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[0].Passed {
		t.Fatalf("expected P1 to pass on stream with CorpAction, got %+v", v.Propositions[0])
	}
}

func TestP1MutatedSeriesPreservesSchemaUnitAndPassesCausality(t *testing.T) {
	cal, _ := spec.CalendarByName("KRX")
	interner := spec.NewMutableInternerFrom(nil)
	idA := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	idB := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "000660"}
	kA := interner.Intern(idA, spec.BoardKOSPI)
	kB := interner.Intern(idB, spec.BoardKOSPI)

	var facts []timeline.Fact
	seq := uint64(1)
	d := timeline.MakeDate(2024, time.March, 4)
	for i := 0; i < 8; i++ {
		d = cal.NextOrSameTradingDay(d)
		tsUs := cal.SessionCloseMicros(d)
		ts := timeline.Timestamps{SourceEvent: tsUs, SourceAvailable: tsUs, LocalReceived: tsUs, IngestSeq: seq}
		facts = append(facts, timeline.NewSeriesFact(ts, 0, timeline.SeriesPayload{
			Date: d, Series: "VKOSPI", Unit: timeline.UnitINDEX, Value: mustInt128(18 + int64(i)),
			RevisionID: "r1", AvailableTs: tsUs,
		}))
		seq++
		facts = append(facts, buildKRXBarFact(seq, d, kA, 10_000+int64(i)*100, timeline.FactFlagBarVerifiedRaw))
		seq++
		facts = append(facts, buildKRXBarFact(seq, d, kB, 50_000+int64(i)*100, timeline.FactFlagBarVerifiedRaw))
		seq++
		d = d.AddDays(1)
	}
	fac := newTestSplitFactFactory()
	fac.addDataset("dev.manifest.json", facts, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d",
		Interner: interner, TradableInstrumentKeys: []uint32{kA, kB},
		SeriesIDs:    []string{"VKOSPI"},
		PresentKinds: []timeline.FactKind{timeline.FactBar, timeline.FactSeries},
	})
	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.StrategyFactory = func() runtime.Strategy {
		bought := false
		return &funcTestStrat{
			name: "series_unit_strict",
			onFact: func(ev timeline.Causal[timeline.Fact], _ runtime.PortfolioView) error {
				f := ev.Value()
				if f.Kind == timeline.FactSeries {
					if sm, ok := f.SeriesMeta(); ok && sm.Unit != timeline.UnitINDEX {
						return fmt.Errorf("unexpected series unit %s", sm.Unit)
					}
				}
				return nil
			},
			fn: func(availUs int64, view runtime.PortfolioView) ([]runtime.Intent, error) {
				if bought {
					return nil, nil
				}
				bought = true
				return []runtime.Intent{{
					IntentID: fmt.Sprintf("b-%d", availUs), Action: runtime.IntentSubmit,
					Realm: view.DefaultRealm(), InstrumentID: idA, Side: spec.SideBuy, OrderType: spec.OrderMarket, TIF: spec.TIFDay, Qty: mustInt128(10),
				}}, nil
			},
		}
	}
	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Propositions[0].Passed {
		t.Fatalf("expected P1 to pass on unit-strict series strategy, got %+v", v.Propositions[0])
	}
}
