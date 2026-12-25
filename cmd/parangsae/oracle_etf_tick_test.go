package main

import (
	"testing"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestOracleETFTickFollowsTheDecember2023Cutover(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		date string
		won  int64
		want int64
	}{
		{"2023-01-25", 1853, 5},
		{"2023-12-08", 1853, 5},
		{"2023-12-11", 1853, 1},
		{"2023-12-11", 1999, 1},
		{"2023-12-11", 2000, 5},
	} {
		d := wp11MustOracleDate(t, c.date)
		if got := wp11OracleTickWon(c.won, "KRX_ETF", d); got != c.want {
			t.Errorf("oracle tick of a %d won ETF on %s = %d, want %d", c.won, c.date, got, c.want)
		}
		if got := spec.KRXTickSize(wp9Px(c.won), spec.BoardETF, d.timeline()); got.Cmp(wp9Px(c.want)) != 0 {
			t.Errorf("engine tick of a %d won ETF on %s = %s, want %d", c.won, c.date, got.String(), c.want)
		}
	}
}

func TestOracleLocksAnETFClosingAtLimitUpOnTheFiveWonGrid(t *testing.T) {
	t.Parallel()
	d := wp11MustOracleDate(t, "2023-06-13")
	bar := &wp11OracleBar{
		prevClose: wp11Mul(wp11Int(1_455), wp11Int(wp11Scale)),
		low:       wp11Mul(wp11Int(1_455), wp11Int(wp11Scale)),
		high:      wp11Mul(wp11Int(1_890), wp11Int(wp11Scale)),
		close:     wp11Mul(wp11Int(1_890), wp11Int(wp11Scale)),
	}
	if got := wp11OracleClosingAuctionLock(bar, "KRX_ETF", d, true); got != "limit_up_lock" {
		t.Fatalf("1,455 won plus 30%% floors to 1,890 won on the 5-won grid, so a closing buy there is locked, got %q", got)
	}
	tb := timeline.BarPayload{Date: d.timeline(), PrevClose: wp9Px(1_455), Low: wp9Px(1_455), High: wp9Px(1_890), Close: wp9Px(1_890)}
	if !spec.CheckKRXClosingAuctionLock(tb, spec.BoardETF, true) {
		t.Fatalf("spec.CheckKRXClosingAuctionLock expected true for 1455->1890 ETF buy")
	}
}
