package court

import (
	"context"
	"errors"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestHoldoutDisjointMarketAndSharedSymbolChecks(t *testing.T) {
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")

	devRenamedFacts, devRenamedMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	_ = devRenamedFacts
	internerOther := spec.NewMutableInternerFrom(nil)
	otherSyms := []string{"009010", "009020", "009030", "009040", "009050"}
	var otherKeys []uint32
	for _, s := range otherSyms {
		otherKeys = append(otherKeys, internerOther.Intern(spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: s}, spec.BoardKOSPI))
	}
	holdOtherFacts := append([]timeline.Fact(nil), holdFacts...)
	for i, f := range holdOtherFacts {
		holdOtherFacts[i].InstrumentKey = otherKeys[(int(f.InstrumentKey)-1)%len(otherKeys)]
	}
	holdOtherMeta := holdMeta
	holdOtherMeta.Interner = internerOther
	holdOtherMeta.TradableInstrumentKeys = otherKeys
	holdOtherMeta.DisclosureInstrumentKeys = nil

	fac := newTestSplitFactFactory()
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold.manifest.json", holdFacts, holdMeta)
	fac.addDataset("hold_other.manifest.json", holdOtherFacts, holdOtherMeta)
	_ = devRenamedMeta

	signer, kr := testKeyringAndSigner(t)
	trialLog := canonicalTestLog(t)

	reqNoShare := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	reqNoShare.TrialLog = trialLog
	reqNoShare.PreregPath = preregPathFor(trialLog)
	reqNoShare.PreregSHA256 = ""
	reqNoShare.UnlockHoldout = true
	reqNoShare.HoldoutManifestPath = "hold_other.manifest.json"
	reqNoShare.HoldoutStart = "2025-01-01"
	reqNoShare.HoldoutEnd = "2025-12-31"
	reqNoShare.ReceiptSigner = signer
	reqNoShare.ReceiptKeyring = &kr

	if _, err := Judge(context.Background(), reqNoShare); !errors.Is(err, ErrNoSharedSymbol) {
		t.Fatalf("expected ErrNoSharedSymbol when dev & holdout share no instrument, got %v", err)
	}

	holdFilingMeta := holdOtherMeta
	holdFilingMeta.DisclosureInstrumentKeys = otherKeys[:1]
	fac.addDataset("hold_other_filing.manifest.json", holdOtherFacts, holdFilingMeta)
	reqFiling := reqNoShare
	reqFiling.SelectsByFilings = true
	reqFiling.HoldoutManifestPath = "hold_other_filing.manifest.json"
	if err := checkHoldoutMarkets(reqFiling, devMeta, holdFilingMeta); err != nil {
		t.Fatalf("selects_by_filings with disclosure on holdout tradable instrument must pass: %v", err)
	}
}

func TestDevRunPrevalidatesHoldoutManifestWithoutSignerOrUnlock(t *testing.T) {
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	holdOtherFacts, holdOtherMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	internerOther := spec.NewMutableInternerFrom(nil)
	var otherKeys []uint32
	for _, sym := range []string{"005930", "000660"} {
		k := internerOther.Intern(spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: sym}, spec.BoardKOSPI)
		otherKeys = append(otherKeys, k)
	}
	holdOtherMeta.Interner = internerOther
	holdOtherMeta.TradableInstrumentKeys = otherKeys
	holdOtherMeta.DisclosureInstrumentKeys = nil

	fac := newTestSplitFactFactory()
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold.manifest.json", holdFacts, holdMeta)
	fac.addDataset("hold_other.manifest.json", holdOtherFacts, holdOtherMeta)

	trialLog := canonicalTestLog(t)

	badReq := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	badReq.TrialLog = trialLog
	badReq.PreregPath = preregPathFor(trialLog)
	badReq.PreregSHA256 = ""
	badReq.UnlockHoldout = false
	badReq.HoldoutManifestPath = "hold_other.manifest.json"
	badReq.HoldoutStart = "2025-01-01"
	badReq.HoldoutEnd = "2025-12-31"

	if _, err := Judge(context.Background(), badReq); !errors.Is(err, ErrNoSharedSymbol) {
		t.Fatalf("dev-only run with disjoint holdout manifest must fail with ErrNoSharedSymbol, got %v", err)
	}
	logAfterBad, err := forward.ReadTrialLog(trialLog.path)
	if err != nil || len(logAfterBad.TrialsV2) != 0 {
		t.Fatalf("refused holdout manifest precheck must record 0 trials, got rows=%d err=%v", len(logAfterBad.TrialsV2), err)
	}

	okReq := badReq
	okReq.HoldoutManifestPath = "hold.manifest.json"
	v, err := Judge(context.Background(), okReq)
	if err != nil {
		t.Fatalf("compatible holdout manifest on dev-only run without ReceiptSigner must pass, got %v", err)
	}
	if v.Status != StatusDevPass {
		t.Fatalf("expected DEV_PASS, got %s", v.Status)
	}
}
