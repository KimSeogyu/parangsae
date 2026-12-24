package court

import (
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestTrialRowAndReceiptRecordTheBarSymbolsOfTheDevWindow(t *testing.T) {
	day := func(year int, month time.Month, d int) timeline.Date { return timeline.MakeDate(year, month, d) }
	stream, err := timeline.NewStream([]timeline.Fact{
		mkCourtBarFact(1, day(2024, time.March, 4), "001110", 10_000, 0, true),
		mkCourtBarFact(2, day(2024, time.March, 5), "001010", 10_000, 0, true),
		mkCourtBarFact(3, day(2024, time.March, 6), "001110", 10_000, 0, true),
		mkCourtBarFact(4, day(2025, time.March, 4), "009990", 10_000, 0, true),
	})
	if err != nil {
		t.Fatal(err)
	}
	trialLog := canonicalTestLog(t)
	v := w2JudgeOnLog(t, trialLog, "H_BAR_SYMBOLS", func(req *TrialRequest) {
		req.Stream = stream
		req.StrategyFactory = func() engine.Strategy { return &multiTradeStrat{} }
	})
	rows, err := forward.ReadTrials(trialLog.path)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	const want = "001010:KRX_STOCK,001110:KRX_STOCK"
	if got := v.Provenance.Config.BarSymbols; got != want {
		t.Errorf("receipt bar symbols %q, want the judged dev symbols %q without the holdout symbol", got, want)
	}
	if got := rows[0].Config.BarSymbols; got != want {
		t.Errorf("trial row bar symbols %q, want %q", got, want)
	}
}
