package court

import (
	"context"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestTrialRowAndReceiptRecordTheUniverseOfTheDevWindow(t *testing.T) {
	day := func(year int, month time.Month, d int) timeline.Date { return timeline.MakeDate(year, month, d) }
	interner := spec.NewMutableInternerFrom(nil)
	id1 := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "001010"}
	id2 := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "001110"}
	idHold := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "009990"}
	k1 := interner.Intern(id1, spec.BoardKOSPI)
	k2 := interner.Intern(id2, spec.BoardKOSPI)
	kHold := interner.Intern(idHold, spec.BoardKOSPI)

	devFacts := []timeline.Fact{
		buildKRXBarFact(1, day(2024, time.March, 4), k2, 10_000, timeline.FactFlagBarVerifiedRaw),
		buildKRXBarFact(2, day(2024, time.March, 5), k1, 10_000, timeline.FactFlagBarVerifiedRaw),
		buildKRXBarFact(3, day(2024, time.March, 6), k2, 10_000, timeline.FactFlagBarVerifiedRaw),
	}
	holdFacts := []timeline.Fact{
		buildKRXBarFact(4, day(2025, time.March, 4), kHold, 10_000, timeline.FactFlagBarVerifiedRaw),
	}
	fac := newTestSplitFactFactory()
	fac.addDataset("dev.manifest.json", devFacts, forward.ManifestMeta{
		Split: "dev", AssetClass: spec.AssetKRXEquity, BarInterval: "1d",
		Interner: interner, TradableInstrumentKeys: []uint32{k2, k1},
	})
	fac.addDataset("hold.manifest.json", holdFacts, forward.ManifestMeta{
		Split: "holdout", AssetClass: spec.AssetKRXEquity, BarInterval: "1d",
		HoldoutStart: "2025-01-01", HoldoutEnd: "2025-12-31",
		Interner: interner, TradableInstrumentKeys: []uint32{kHold},
	})

	trialLog := canonicalTestLog(t)
	req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req.HypothesisID = "H_BAR_SYMBOLS"
	req.TrialLog = trialLog
	req.PreregPath = preregPathFor(trialLog)
	req.PreregSHA256 = ""

	v, err := Judge(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	log, err := forward.ReadTrialLog(trialLog.path)
	if err != nil || len(log.TrialsV2) != 1 {
		t.Fatalf("rows=%d err=%v", len(log.TrialsV2), err)
	}
	if len(v.Receipt.Payload.Universe) != 2 || v.Receipt.Payload.Universe[0] != id1 || v.Receipt.Payload.Universe[1] != id2 {
		t.Errorf("receipt universe %+v, want sorted [%s %s] without holdout symbol", v.Receipt.Payload.Universe, id1, id2)
	}
	if log.TrialsV2[0].UniverseSpecSHA256 != v.Receipt.Payload.UniverseSpecSHA256 {
		t.Errorf("trial row universe_spec_sha256 %q != receipt %q", log.TrialsV2[0].UniverseSpecSHA256, v.Receipt.Payload.UniverseSpecSHA256)
	}
}
