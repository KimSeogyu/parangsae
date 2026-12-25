package forward

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func TestCommittedTrialLogStillVerifiesAndTakesAV2Row(t *testing.T) {
	raw, err := os.ReadFile("../../research/prereg/trials.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := ReadTrialLog(path)
	if err != nil || len(before.TrialsV1) != 9 || len(before.TrialsV2) != 0 {
		t.Fatalf("committed rows must keep their hash chain: v1=%d v2=%d err=%v", len(before.TrialsV1), len(before.TrialsV2), err)
	}
	if got := CountByAssetClass(before, spec.AssetKRXEquity, 9); got != 9 {
		t.Fatalf("KRX count=%d want 9", got)
	}
	if got := CountByAssetClass(before, spec.AssetCryptoSpotPerp, 9); got != 0 {
		t.Fatalf("CRYPTO count=%d want 0", got)
	}
	anchor, err := RecordTrialV2(path, TrialRecordV2{
		AssetClass:          spec.AssetCryptoSpotPerp,
		HypothesisID:        "H_NEXT_V2",
		StrategyID:          "crypto_funding_carry_v1",
		CanonicalSpecSHA256: strings.Repeat("a", 64),
		PreregSHA256:        strings.Repeat("b", 64),
		DevManifestSHA256:   strings.Repeat("c", 64),
		ReportingCurrency:   spec.AssetUSDT,
		LiquidityPolicy:     spec.LiquidityVolumeCap,
		MaxParticipationBps: fixed.MustBps(1000),
		UniverseSpecSHA256:  strings.Repeat("d", 64),
		CourtCodeVersion:    CourtCodeVersion,
		StrategyCodeSHA256:  strings.Repeat("e", 64),
		BarInterval:         "1h",
		EvalReturnInterval:  spec.ReturnInterval1D,
		PeriodsPerYear:      "365",
		DevSRAnnual:         "1.85",
		Status:              "DEV_PASS",
		Date:                "2026-12-24",
	}, true)
	if err != nil || anchor.TrialSeq != 10 || !anchor.Canonical {
		t.Fatalf("anchor=%+v err=%v", anchor, err)
	}
	after, err := ReadTrialLog(path)
	if err != nil || len(after.TrialsV1) != 9 || len(after.TrialsV2) != 1 {
		t.Fatalf("after read: v1=%d v2=%d err=%v", len(after.TrialsV1), len(after.TrialsV2), err)
	}
	if got := after.TrialsV2[0]; got.TrialSeq != 10 || got.RecordSHA256 != anchor.RecordSHA256 {
		t.Fatalf("v2 row mismatch: %+v vs anchor %+v", got, anchor)
	}
	if got := CountByAssetClass(after, spec.AssetKRXEquity, 10); got != 9 {
		t.Fatalf("KRX count after=%d want 9", got)
	}
	if got := CountByAssetClass(after, spec.AssetCryptoSpotPerp, 10); got != 1 {
		t.Fatalf("CRYPTO count after=%d want 1", got)
	}
}
