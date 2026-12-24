package court

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func krxETFBuyHoldRequest(t *testing.T, track Track, policy instrument.LiquidityPolicy) TrialRequest {
	t.Helper()
	initCash, err := fixed.CashFromInt(100_000_000)
	if err != nil {
		t.Fatal(err)
	}
	return TrialRequest{
		HypothesisID:    "H_TRACK_LIQUIDITY",
		PreregSHA256:    strings.Repeat("a", 64),
		Stream:          buildBetaAuditSyntheticStream(20),
		StrategyFactory: func() engine.Strategy { return &betaSingleBuyHoldStrat{} },
		Track:           track,
		Config: engine.RunConfig{
			Mode:                execution.ModeBacktest,
			InitialCash:         initCash,
			Costs:               instrument.DefaultKRXSchedule(instrument.MarketKRXETF),
			LiquidityPolicy:     policy,
			IdleCashRateBps:     fixed.NewBps(300),
			FillDelayBars:       1,
			MaxParticipationBps: fixed.NewBps(1000),
			HoldoutStart:        timeline.MakeDate(2025, time.January, 1),
		},
	}
}

func TestAlphaTrackRefusesFillsWithoutASizeLimitAndRecordsNoTrial(t *testing.T) {
	req := krxETFBuyHoldRequest(t, TrackAlpha, instrument.LiquidityETFLP)
	path := filepath.Join(t.TempDir(), "trials.jsonl")
	var err error
	if req.TrialLog, err = ScratchTrialLog(path); err != nil {
		t.Fatal(err)
	}
	if _, err := Judge(req); !errors.Is(err, ErrAlphaLiquidityPolicy) {
		t.Fatalf("Judge error = %v, want %v", err, ErrAlphaLiquidityPolicy)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a refused request must not record a trial, stat err = %v", err)
	}
}

func TestEachTrackAcceptsTheLiquidityPoliciesMeantForIt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		track  Track
		policy instrument.LiquidityPolicy
	}{
		{"alpha volume_cap", TrackAlpha, instrument.LiquidityVolumeCap},
		{"beta_audit volume_cap", TrackBetaAudit, instrument.LiquidityVolumeCap},
		{"beta_audit etf_lp", TrackBetaAudit, instrument.LiquidityETFLP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := Judge(krxETFBuyHoldRequest(t, tc.track, tc.policy))
			if err != nil {
				t.Fatal(err)
			}
			if got, want := v.Provenance.Config.LiquidityPolicy, instrument.FormatLiquidityPolicy(tc.policy); got != want {
				t.Fatalf("receipt liquidity_policy = %q, want %q", got, want)
			}
		})
	}
}
