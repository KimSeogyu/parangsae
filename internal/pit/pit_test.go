package pit

import (
	"errors"
	"testing"
	"time"

	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

func TestBitemporalDisclosureChainBlocksFutureAmendment(t *testing.T) {
	recs := []DisclosureRecord{
		{
			RceptNo:     "20240101000001",
			StockCode:   "005930",
			ReportName:  "공개매수신고서",
			EventTs:     timeline.NewEventTs(100),
			AvailableTs: timeline.NewAvailableTs(100),
			Payload:     "PRICE=10000",
		},
		{
			RceptNo:     "20240110000002",
			Supersedes:  "20240101000001",
			StockCode:   "005930",
			ReportName:  "[기재정정]공개매수신고서",
			EventTs:     timeline.NewEventTs(100),
			AvailableTs: timeline.NewAvailableTs(200),
			Payload:     "PRICE=12000",
		},
	}
	at150 := ResolveDisclosuresAt(recs, timeline.NewDecisionTime(150))
	if len(at150) != 1 || at150[0].RceptNo != "20240101000001" {
		t.Fatalf("at t=150 must see initial filing only, got %+v", at150)
	}
	at200 := ResolveDisclosuresAt(recs, timeline.NewDecisionTime(200))
	if len(at200) != 1 || at200[0].RceptNo != "20240110000002" {
		t.Fatalf("at t=200 must see superseding amendment only, got %+v", at200)
	}
}

func TestKRXBarHygieneCatchesHaltLimitUpAndAdjustedTickDistortion(t *testing.T) {
	d := timeline.MakeDate(2024, time.July, 10)
	p10k, _ := fixed.PriceFromInt(10_000)
	p13k, _ := fixed.PriceFromInt(13_000)
	pBad, _ := fixed.PriceFromInt(29_732)
	v100, _ := fixed.QtyFromInt(100)
	v0, _ := fixed.NewQty(0)

	halted := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: p10k, RawLow: p10k, RawClose: p10k, Volume: v0, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(halted, true); got != HygieneHalted {
		t.Fatalf("expected halted, got %s", got)
	}

	limitUp := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p13k, RawHigh: p13k, RawLow: p13k, RawClose: p13k, PrevClose: p10k, Volume: v100, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(limitUp, true); got != HygieneLimitUpLock {
		t.Fatalf("expected limit_up_lock on buy, got %s", got)
	}
	if got := CheckKRXBarHygiene(limitUp, false); got != HygieneOK {
		t.Fatalf("sell at limit_up_lock should be allowed, got %s", got)
	}

	distorted := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: pBad, RawHigh: pBad, RawLow: pBad, RawClose: pBad, Volume: v100, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(distorted, true); got != HygieneTickGridDistorted {
		t.Fatalf("expected tick_grid_distorted, got %s", got)
	}
}

func TestSECPITAndSplitAdjustmentSNDK8x(t *testing.T) {
	asOf := timeline.MakeDate(2024, time.May, 15)
	filings := []SECFiling{
		{StartDate: timeline.MakeDate(2023, 1, 1), EndDate: timeline.MakeDate(2023, 12, 31), FiledDate: timeline.MakeDate(2024, 2, 15), ValueTicks: 100},
		{StartDate: timeline.MakeDate(2023, 1, 1), EndDate: timeline.MakeDate(2023, 12, 31), FiledDate: timeline.MakeDate(2024, 5, 10), ValueTicks: 105},
		{StartDate: timeline.MakeDate(2023, 1, 1), EndDate: timeline.MakeDate(2023, 12, 31), FiledDate: timeline.MakeDate(2024, 8, 10), ValueTicks: 999},
	}
	sel := SelectLatestSECPIT(filings, asOf)
	if len(sel) != 1 || sel[0].ValueTicks != 105 {
		t.Fatalf("expected latest <= asOf (105), got %+v", sel)
	}
	q, _ := fixed.QtyFromInt(100)
	adj, err := AdjustSharesForSplits(q, timeline.MakeDate(2024, 3, 31), asOf, []SplitEvent{
		{Date: timeline.MakeDate(2024, 3, 31), Num: 2, Den: 1},
		{Date: timeline.MakeDate(2024, 4, 20), Num: 8, Den: 1},
		{Date: timeline.MakeDate(2024, 6, 1), Num: 3, Den: 1},
	})
	if err != nil || adj.WholeInt() != 800 {
		t.Fatalf("expected 800 shares (strictly inside (sharesEnd, asOf]), got %d (%v)", adj.WholeInt(), err)
	}
	if err := CheckYieldSanity(fixed.NewBps(26_240), fixed.NewBps(5_000)); !errors.Is(err, ErrExtremeYield) {
		t.Fatalf("expected ErrExtremeYield")
	}
}
