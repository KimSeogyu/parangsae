package sim

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func TestAnAuctionOrderWaitsForRowsThatKISLeftOutOnce(t *testing.T) {
	unadjusted := func(r rowSpec) rowSpec {
		r.adjClose = 0
		return r
	}
	first, second, third := flatRow(21, 10_000, 9_700), flatRow(22, 10_000, 9_700), flatRow(23, 9_700, 9_700)
	last := flatRow(24, 9_700, 9_700)
	for name, incomplete := range map[string][]rowSpec{
		"the adjusted close of an earlier session":     {first, unadjusted(second), third, last},
		"the adjusted close of the first session":      {unadjusted(first), second, third, last},
		"the row of the first session":                 {second, third, last},
		"the row before the session with a new factor": {first, third, last},
	} {
		for side, wantHeld := range map[ledger.Side]int64{ledger.SideSell: 0, ledger.SideBuy: 200} {
			t.Run(name+" "+sideName(side), func(t *testing.T) {
				v := newVenue(t, 10_000_000)
				v.holdBoughtOn21(100)
				v.quote(etf, 9_700, 1_000_000)
				v.trade("moc", 24, 15, 25, side, 100)
				v.setPayout(etf, 23, 300)
				v.replaceRows(etf, incomplete...)
				var logs bytes.Buffer
				v.broker.cfg.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
				for _, at := range [][2]int{{24, 18}, {28, 9}} {
					v.now = kst(at[0], at[1], 0, 0)
					v.wantOrder("moc", execution.StateAcked, 0, "0")
					v.wantVerifyError(ErrMarketData)
				}
				if !strings.Contains(logs.String(), "\"level\":\"WARN\",\"msg\":\"simulated order stays open") {
					t.Fatalf("an order that waits must be logged\n%s", logs.String())
				}
				v.replaceRows(etf, first, second, third, last)
				v.wantOrder("moc", execution.StateFilled, 100, "9700")
				v.wantBooked(paid(etf, 23, 300, 100))
				if held := v.account().Positions[etf].WholeInt(); held != wantHeld {
					t.Fatalf("holds %d shares, want %d", held, wantHeld)
				}
			})
		}
	}
}
