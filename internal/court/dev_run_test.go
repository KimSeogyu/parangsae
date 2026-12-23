package court

import (
	"errors"
	"testing"
)

func TestDevRunOfReturnsTheRunTheVerdictWasJudgedOn(t *testing.T) {
	for _, track := range []Track{TrackAlpha, TrackBetaAudit} {
		req := locatedRequest(TrialLog{})
		req.Track = track
		req.CumulativeTrialsM = 1
		v, err := Judge(req)
		if err != nil {
			t.Fatal(err)
		}
		run, err := DevRunOf(v)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(run.EquityCurve); n == 0 || run.EquityCurve[n-1].Equity.Ticks() != v.FinalEquityTicks {
			t.Errorf("%s: the dev run must end at the judged final equity %d", track, v.FinalEquityTicks)
		}
	}
}

func TestDevRunOfAVerdictWithoutARunIsAnError(t *testing.T) {
	if run, err := DevRunOf(Verdict{Status: StatusRefuted}); run != nil || !errors.Is(err, ErrMissingDevRun) {
		t.Fatalf("got run=%v err=%v, want ErrMissingDevRun", run, err)
	}
}
