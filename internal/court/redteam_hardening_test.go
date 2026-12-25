package court

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/event/buyback"
	"github.com/KimSeogyu/parangsae/internal/event/codec"
	"github.com/KimSeogyu/parangsae/internal/event/contract"
	"github.com/KimSeogyu/parangsae/internal/event/governance"
	"github.com/KimSeogyu/parangsae/internal/event/mezzanine"
	"github.com/KimSeogyu/parangsae/internal/event/ownership"
	"github.com/KimSeogyu/parangsae/internal/event/rights"
	"github.com/KimSeogyu/parangsae/internal/event/tender"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestHardening_HoldoutReplayBlockedOnRenameAndWindowOverlap(t *testing.T) {
	fac := newTestSplitFactFactory()
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold.manifest.json", holdFacts, holdMeta)

	holdOverlapFacts, holdOverlapMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")
	const ninetyDaysUs = int64(90 * 24 * time.Hour / time.Microsecond)
	for i := range holdOverlapFacts {
		holdOverlapFacts[i].TS.SourceEvent += ninetyDaysUs
		holdOverlapFacts[i].TS.SourceAvailable += ninetyDaysUs
		holdOverlapFacts[i].TS.LocalReceived += ninetyDaysUs
	}
	holdOverlapMeta.ManifestSHA256 = strings.Repeat("9", 64)
	holdOverlapMeta.HoldoutStart = "2025-06-01"
	holdOverlapMeta.HoldoutEnd = "2025-12-31"
	fac.addDataset("hold_overlap.manifest.json", holdOverlapFacts, holdOverlapMeta)

	signer, kr := testKeyringAndSigner(t)
	trialLog := canonicalTestLog(t)

	req1 := defaultCourtTestRequest(t, fac, "dev.manifest.json")
	req1.HypothesisID = "hyp_1"
	req1.StrategyID = "strat_v1"
	req1.TrialLog = trialLog
	req1.PreregPath = preregPathFor(trialLog)
	req1.PreregSHA256 = ""
	req1.UnlockHoldout = true
	req1.HoldoutManifestPath = "hold.manifest.json"
	req1.HoldoutStart = "2025-01-01"
	req1.HoldoutEnd = "2025-12-31"
	req1.ReceiptSigner = signer
	req1.ReceiptKeyring = &kr

	v1, err := Judge(context.Background(), req1)
	if err != nil || v1.Status != StatusProvenValid {
		t.Fatalf("first unlock expected PROVEN_VALID, got err=%v:\n%s", err, FormatVerdict(v1))
	}

	req2 := req1
	req2.HypothesisID = "hyp_2"
	req2.StrategyID = "strat_v2"
	req2.HoldoutManifestPath = "hold_overlap.manifest.json"
	req2.HoldoutStart = "2025-06-01"
	req2.HoldoutEnd = "2025-12-31"
	if _, err := Judge(context.Background(), req2); !errors.Is(err, forward.ErrHoldoutAlreadyUsed) {
		t.Fatalf("overlapping (AssetClass, DateRange) with renamed strategy must fail with ErrHoldoutAlreadyUsed, got %v", err)
	}
}

func TestHardening_MutateAllConcreteDisclosureDetailsWithoutAnyFallback(t *testing.T) {
	cal, _ := spec.CalendarByName("KRX")
	d := timeline.MakeDate(2024, time.March, 4)
	cases := []struct {
		name   string
		detail event.DisclosureDetail
	}{
		{"buyback", buyback.Doc{RceptNo: "20240304000001", RceptDate: d, StockCode: "005930", Action: buyback.ActionAcquire, Shares: 100, AmountKRW: 1000}},
		{"contract", contract.Doc{RceptNo: "20240304000002", RceptDate: d, StockCode: "005930", ContractAmountKRW: 5000, SalesRatioBps: fixed.NewSignedBps(1500)}},
		{"ownership", ownership.Doc{RceptNo: "20240304000003", RceptDate: d, StockCode: "005930", DeltaShares: 200, Purpose: ownership.PurposeSimple}},
		{"mezzanine", mezzanine.Doc{RceptNo: "20240304000004", RceptDate: d, StockCode: "005930", ConversionPrice: 10000}},
		{"governance", governance.Doc{RceptNo: "20240304000005", RceptDate: d, StockCode: "005930", DPS: 500, AuditOpinion: "unqualified"}},
		{"tender_offer", tender.OfferDoc{RceptNo: "20240304000006", RceptDate: d, StockCode: "005930", OfferPrice: mustInt128(12000), TargetShares: mustInt128(1000), Condition: tender.ConditionUnconditionalFull}},
		{"tender_result", tender.ResultDoc{RceptNo: "20240304000007", RceptDate: d, StockCode: "005930", BoughtShares: mustInt128(500)}},
		{"rights", rights.RightsOfferingDoc{RceptNo: "20240304000008", RceptDate: d, StockCode: "005930", IssuePrice: mustInt128(8000), NewShares: mustInt128(1000), AllotRatio: mustInt128(1)}},
		{"quarantined", event.QuarantinedDisclosure{Family: event.FamilyBuyback, RceptNo: "20240304000009", UnreadFields: []string{"amount"}}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pd := event.ParsedDisclosure{
				Family: tc.detail.DisclosureFamily(), RceptNo: cases[i].name, StockCode: "005930", EventDate: d, Detail: tc.detail,
			}
			switch d0 := tc.detail.(type) {
			case buyback.Doc:
				pd.RceptNo = d0.RceptNo
			case contract.Doc:
				pd.RceptNo = d0.RceptNo
			case ownership.Doc:
				pd.RceptNo = d0.RceptNo
			case mezzanine.Doc:
				pd.RceptNo = d0.RceptNo
			case governance.Doc:
				pd.RceptNo = d0.RceptNo
			case tender.OfferDoc:
				pd.RceptNo = d0.RceptNo
			case tender.ResultDoc:
				pd.RceptNo = d0.RceptNo
			case rights.RightsOfferingDoc:
				pd.RceptNo = d0.RceptNo
			case event.QuarantinedDisclosure:
				pd.RceptNo = d0.RceptNo
			}
			f, err := codec.ToDisclosureFact(pd, 1, cal, uint64(i+1))
			if err != nil {
				t.Fatal(err)
			}
			mut, err := mutateFutureFact(f)
			if err != nil {
				t.Fatalf("mutateFutureFact failed: %v", err)
			}
			origJSON, _ := f.DisclosureJSON()
			mutJSON, _ := mut.DisclosureJSON()
			if string(origJSON) == string(mutJSON) {
				t.Fatalf("%s disclosure mutation produced identical JSON: %s", tc.name, origJSON)
			}
		})
	}
}

func TestR2_03_CourtP3DropTop1DeterministicOnTiedUnderlyingPnL(t *testing.T) {
	base := runtime.RunResult{
		UnderlyingPnL: map[string]runtime.UnderlyingPnL{
			"001010": {UnderlyingCode: "001010", RealizedNetPnL: mustInt128(50_000)},
			"001110": {UnderlyingCode: "001110", RealizedNetPnL: mustInt128(50_000)},
		},
	}
	rem, fail := checkDropTop1Outlier(base, mustInt128(100_000))
	if fail.summary != "" || rem.Cmp(mustInt128(50_000)) != 0 {
		t.Fatalf("tied 2-underlying PnL must deterministically leave 50000, got rem=%s fail=%+v", rem.String(), fail)
	}
}
