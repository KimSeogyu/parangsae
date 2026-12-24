package engine_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/engine"
	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func steppingAsks(t *testing.T, quotes, step int) *timeline.Stream {
	t.Helper()
	data := make([]marketData, quotes)
	for i := range data {
		ask := 2*quotes + step*i
		data[i] = marketData{at: time.Duration(i) * time.Millisecond, kind: "quote", bid: fmt.Sprintf("%dx5", ask-1), ask: fmt.Sprintf("%dx5", ask)}
	}
	return marketDataStream(t, data)
}

func fastestRunBuyingEveryQuote(t *testing.T, stream *timeline.Stream) time.Duration {
	t.Helper()
	cfg := usBookCfg(t, 1)
	cfg.InitialCash, cfg.Accounting = mustCashInt(t, 10_000_000_000), ledger.AccountingAvgCost
	fastest := time.Duration(0)
	for range 3 {
		start := time.Now()
		res, err := engine.Run(stream, &bookStepStrat{name: "buys_every_quote", fn: func(_ *engine.CausalContext, step int) ([]execution.OrderRequest, error) {
			ord := order(t, ledger.SideBuy, 1, 0, execution.TIFIOC)
			ord.ClientOrderID = fmt.Sprintf("order-%d", step)
			return []execution.OrderRequest{ord}, nil
		}}, cfg)
		took := time.Since(start)
		if err != nil || len(res.Fills) != stream.Len()-1 {
			t.Fatalf("setup: every order must fill, got %d fills of %d quotes, err=%v", len(res.Fills), stream.Len(), err)
		}
		if fastest == 0 || took < fastest {
			fastest = took
		}
	}
	return fastest
}

func TestBuyingDownAFallingAskCostsNoMoreTimeThanARisingOne(t *testing.T) {
	const quotes = 6_000
	falling := fastestRunBuyingEveryQuote(t, steppingAsks(t, quotes, -1))
	rising := fastestRunBuyingEveryQuote(t, steppingAsks(t, quotes, 1))
	t.Logf("falling %s, rising %s", falling, rising)
	if falling > 4*rising {
		t.Errorf("falling asks took %s and rising asks %s: every price ever taken is scanned again on each quote", falling, rising)
	}
}
