package court

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func TestAHoldoutManifestThatCannotBeJudgedLeavesTheHoldoutUnspent(t *testing.T) {
	devFacts, devMeta := buildSyntheticEdgeDataset(t, 2024, "dev")
	holdFacts, holdMeta := buildSyntheticEdgeDataset(t, 2025, "holdout")

	fac := newTestSplitFactFactory()
	fac.addDataset("dev.manifest.json", devFacts, devMeta)
	fac.addDataset("hold_good.manifest.json", holdFacts, holdMeta)

	badSplit := holdMeta
	badSplit.Split = "dev"
	fac.addDataset("hold_bad_split.manifest.json", holdFacts, badSplit)

	badWindow := holdMeta
	badWindow.HoldoutStart = "2026-01-01"
	badWindow.HoldoutEnd = "2026-12-31"
	fac.addDataset("hold_bad_window.manifest.json", holdFacts, badWindow)

	overlapRcept := holdMeta
	overlapRcept.DisclosureRceptNos = append([]string(nil), devMeta.DisclosureRceptNos...)
	fac.addDataset("hold_overlap_rcept.manifest.json", holdFacts, overlapRcept)

	noTradable := holdMeta
	noTradable.TradableInstrumentKeys = nil
	fac.addDataset("hold_empty_tradable.manifest.json", holdFacts, noTradable)

	wrongAsset := holdMeta
	wrongAsset.AssetClass = spec.AssetCryptoSpotPerp
	fac.addDataset("hold_wrong_asset.manifest.json", holdFacts, wrongAsset)

	signer, kr := testKeyringAndSigner(t)

	for name, badManifest := range map[string]string{
		"wrong split":           "hold_bad_split.manifest.json",
		"mismatched window":     "hold_bad_window.manifest.json",
		"overlapping rcept_no":  "hold_overlap_rcept.manifest.json",
		"no tradable keys":      "hold_empty_tradable.manifest.json",
		"mismatched assetClass": "hold_wrong_asset.manifest.json",
	} {
		t.Run(name, func(t *testing.T) {
			trialLog := canonicalTestLog(t)
			req := defaultCourtTestRequest(t, fac, "dev.manifest.json")
			req.HypothesisID = "H_BAD_STREAM"
			req.TrialLog = trialLog
			req.PreregPath = preregPathFor(trialLog)
			req.PreregSHA256 = ""
			req.UnlockHoldout = true
			req.HoldoutManifestPath = badManifest
			req.HoldoutStart = "2025-01-01"
			req.HoldoutEnd = "2025-12-31"
			req.ReceiptSigner = signer
			req.ReceiptKeyring = &kr

			if _, err := Judge(context.Background(), req); err == nil {
				t.Fatalf("expected InspectManifest precheck error for %s", name)
			}
			log, err := forward.ReadTrialLog(trialLog.path)
			if err != nil || len(log.TrialsV2) != 0 || len(log.ResultsV2) != 0 {
				t.Fatalf("failed precheck must leave trial log untouched: %+v err=%v", log, err)
			}

			req.HoldoutManifestPath = "hold_good.manifest.json"
			v, err := Judge(context.Background(), req)
			if err != nil || v.Status != StatusProvenValid {
				t.Fatalf("holdout must still succeed with repaired manifest, err=%v:\n%s", err, FormatVerdict(v))
			}
		})
	}
	_ = errors.Is
	_ = strings.Contains
}
