package court

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

func TestAlphaTrackRefusesFillsWithoutASizeLimitAndRecordsNoTrial(t *testing.T) {
	req := krxETFBuyHoldRequest(t, TrackAlpha, spec.LiquidityETFLP)
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	var err error
	if req.TrialLog, err = ScratchTrialLog(path); err != nil {
		t.Fatal(err)
	}
	if _, err := Judge(context.Background(), req); !errors.Is(err, ErrAlphaLiquidityPolicy) {
		t.Fatalf("Judge error = %v, want %v", err, ErrAlphaLiquidityPolicy)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a refused request must not record a trial, stat err = %v", err)
	}
}

func TestEachTrackAcceptsTheLiquidityPoliciesMeantForIt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		track  string
		policy spec.LiquidityPolicy
		want   spec.LiquidityPolicy
	}{
		{"alpha volume_cap", TrackAlpha, spec.LiquidityVolumeCap, spec.LiquidityVolumeCap},
		{"alpha auto", TrackAlpha, spec.LiquidityAuto, spec.LiquidityVolumeCap},
		{"beta_audit volume_cap", TrackBetaAudit, spec.LiquidityVolumeCap, spec.LiquidityVolumeCap},
		{"beta_audit etf_lp", TrackBetaAudit, spec.LiquidityETFLP, spec.LiquidityETFLP},
		{"beta_audit auto", TrackBetaAudit, spec.LiquidityAuto, spec.LiquidityETFLP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := Judge(context.Background(), krxETFBuyHoldRequest(t, tc.track, tc.policy))
			if err != nil {
				t.Fatal(err)
			}
			if got := v.Receipt.Payload.LiquidityPolicy; got != tc.want {
				t.Fatalf("receipt liquidity_policy = %q, want %q", got, tc.want)
			}
		})
	}
}
