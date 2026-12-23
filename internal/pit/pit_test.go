package pit

import (
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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
	at150, err := ResolveDisclosuresAt(recs, timeline.NewDecisionTime(150))
	if err != nil {
		t.Fatal(err)
	}
	if len(at150) != 1 || at150[0].RceptNo != "20240101000001" {
		t.Fatalf("at t=150 must see initial filing only, got %+v", at150)
	}
	at200, err := ResolveDisclosuresAt(recs, timeline.NewDecisionTime(200))
	if err != nil {
		t.Fatal(err)
	}
	if len(at200) != 1 || at200[0].RceptNo != "20240110000002" {
		t.Fatalf("at t=200 must see superseding amendment only, got %+v", at200)
	}
}

func TestDisclosureIndexSupersedesCycleAndDuplicateGuard(t *testing.T) {
	idxEmpty := NewDisclosureIndex()
	if err := idxEmpty.Add(DisclosureRecord{}); !errors.Is(err, ErrEmptyRceptNo) {
		t.Fatalf("expected ErrEmptyRceptNo, got %v", err)
	}

	idxSelf := NewDisclosureIndex()
	if err := idxSelf.Add(DisclosureRecord{
		RceptNo:     "R1",
		Supersedes:  "R1",
		AvailableTs: timeline.NewAvailableTs(100),
	}); !errors.Is(err, ErrSupersedesCycle) {
		t.Fatalf("expected ErrSupersedesCycle on self-loop, got %v", err)
	}

	idxDup := NewDisclosureIndex()
	if err := idxDup.Add(DisclosureRecord{RceptNo: "R1", AvailableTs: timeline.NewAvailableTs(100)}); err != nil {
		t.Fatal(err)
	}
	if err := idxDup.Add(DisclosureRecord{RceptNo: "R1", AvailableTs: timeline.NewAvailableTs(200)}); !errors.Is(err, ErrSupersedesCycle) {
		t.Fatalf("expected ErrSupersedesCycle on duplicate RceptNo, got %v", err)
	}

	idx2 := NewDisclosureIndex()
	if err := idx2.Add(DisclosureRecord{RceptNo: "A", Supersedes: "B", AvailableTs: timeline.NewAvailableTs(200)}); err != nil {
		t.Fatal(err)
	}
	if err := idx2.Add(DisclosureRecord{RceptNo: "B", Supersedes: "A", AvailableTs: timeline.NewAvailableTs(200)}); !errors.Is(err, ErrSupersedesCycle) {
		t.Fatalf("expected ErrSupersedesCycle on 2-cycle, got %v", err)
	}

	idx3 := NewDisclosureIndex()
	if err := idx3.Add(DisclosureRecord{RceptNo: "A", Supersedes: "B", AvailableTs: timeline.NewAvailableTs(300)}); err != nil {
		t.Fatal(err)
	}
	if err := idx3.Add(DisclosureRecord{RceptNo: "B", Supersedes: "C", AvailableTs: timeline.NewAvailableTs(200)}); err != nil {
		t.Fatal(err)
	}
	if err := idx3.Add(DisclosureRecord{RceptNo: "C", Supersedes: "A", AvailableTs: timeline.NewAvailableTs(100)}); !errors.Is(err, ErrSupersedesCycle) {
		t.Fatalf("expected ErrSupersedesCycle on 3-cycle, got %v", err)
	}

	idx := NewDisclosureIndex()
	streamRecs := []DisclosureRecord{
		{RceptNo: "20240201000005", Supersedes: "20231201000001", AvailableTs: timeline.NewAvailableTs(200)},
		{RceptNo: "20240101000002", AvailableTs: timeline.NewAvailableTs(100)},
		{RceptNo: "20240101000001", AvailableTs: timeline.NewAvailableTs(100)},
		{RceptNo: "20240301000009", Supersedes: "20240101000002", AvailableTs: timeline.NewAvailableTs(300)},
	}
	for _, r := range streamRecs {
		if err := idx.Add(r); err != nil {
			t.Fatalf("unexpected Add error: %v", err)
		}
	}
	if !idx.HasRcept("20240201000005") || idx.HasRcept("20231201000001") {
		t.Fatalf("unexpected HasRcept state")
	}
	act := idx.Active()
	resolved, err := ResolveDisclosuresAt(streamRecs, timeline.NewDecisionTime(300))
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{"20240101000001", "20240201000005", "20240301000009"}
	if len(act) != len(wantOrder) || len(resolved) != len(wantOrder) {
		t.Fatalf("active length mismatch: %+v vs %+v", act, resolved)
	}
	for i, w := range wantOrder {
		if act[i].RceptNo != w || resolved[i].RceptNo != w {
			t.Fatalf("item %d got %s / %s want %s", i, act[i].RceptNo, resolved[i].RceptNo, w)
		}
	}
}

func TestCheckKRXBarHygieneComplete(t *testing.T) {
	d := timeline.MakeDate(2024, time.July, 10)
	p7k, _ := fixed.PriceFromInt(7_000)
	p10k, _ := fixed.PriceFromInt(10_000)
	p11k, _ := fixed.PriceFromInt(11_000)
	p13k, _ := fixed.PriceFromInt(13_000)
	pBad, _ := fixed.PriceFromInt(29_732)
	pZero, _ := fixed.NewPrice(0)
	v100, _ := fixed.QtyFromInt(100)
	v0, _ := fixed.NewQty(0)

	delisted := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: p10k, RawLow: p10k, RawClose: p10k, PrevClose: p10k, Volume: v100, IsDelisted: true, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(delisted, true); got != HygieneDelisted || got.String() != "delisted" {
		t.Fatalf("expected delisted, got %s", got)
	}

	zeroHigh := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: pZero, RawLow: p10k, RawClose: p10k, PrevClose: p10k, Volume: v100, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(zeroHigh, true); got != HygieneZeroPrice || got.String() != "zero_price" {
		t.Fatalf("expected zero_price on zero RawHigh, got %s", got)
	}

	invalidOHLC := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: p11k, RawLow: p11k, RawClose: p10k, PrevClose: p10k, Volume: v100, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(invalidOHLC, true); got != HygieneInvalidOHLC || got.String() != "invalid_ohlc" {
		t.Fatalf("expected invalid_ohlc when RawLow > RawOpen, got %s", got)
	}

	halted := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: p10k, RawLow: p10k, RawClose: p10k, PrevClose: p10k, Volume: v0, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(halted, true); got != HygieneHalted {
		t.Fatalf("expected halted, got %s", got)
	}

	unverified := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: p10k, RawLow: p10k, RawClose: p10k, PrevClose: p10k, Volume: v100, VerifiedRaw: false}
	if got := CheckKRXBarHygiene(unverified, true); got != HygieneUnverifiedRaw {
		t.Fatalf("expected unverified_raw_price, got %s", got)
	}

	distortedHigh := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: pBad, RawLow: p10k, RawClose: p10k, PrevClose: p10k, Volume: v100, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(distortedHigh, true); got != HygieneTickGridDistorted {
		t.Fatalf("expected tick_grid_distorted on off-grid RawHigh, got %s", got)
	}

	distortedLow := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p30k(t), RawHigh: p30k(t), RawLow: pBad, RawClose: p30k(t), PrevClose: p30k(t), Volume: v100, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(distortedLow, true); got != HygieneTickGridDistorted {
		t.Fatalf("expected tick_grid_distorted on off-grid RawLow, got %s", got)
	}

	missingPrev := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p10k, RawHigh: p10k, RawLow: p10k, RawClose: p10k, Volume: v100, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(missingPrev, true); got != HygieneMissingPrevClose || got.String() != "missing_prev_close" {
		t.Fatalf("expected missing_prev_close on flat bar with zero PrevClose, got %s", got)
	}

	limitUp := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p13k, RawHigh: p13k, RawLow: p13k, RawClose: p13k, PrevClose: p10k, Volume: v100, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(limitUp, true); got != HygieneLimitUpLock {
		t.Fatalf("expected limit_up_lock on buy, got %s", got)
	}
	if got := CheckKRXBarHygiene(limitUp, false); got != HygieneOK {
		t.Fatalf("sell at limit_up_lock should be allowed, got %s", got)
	}

	limitDown := MarketBar{Date: d, Market: instrument.MarketKRXKOSPI, RawOpen: p7k, RawHigh: p7k, RawLow: p7k, RawClose: p7k, PrevClose: p10k, Volume: v100, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(limitDown, false); got != HygieneLimitDownLock || got.String() != "limit_down_lock" {
		t.Fatalf("expected limit_down_lock on sell, got %s", got)
	}
	if got := CheckKRXBarHygiene(limitDown, true); got != HygieneOK {
		t.Fatalf("buy at limit_down_lock should be allowed, got %s", got)
	}
}

func p30k(t *testing.T) fixed.Price {
	t.Helper()
	p, err := fixed.PriceFromInt(30_000)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSelectLatestSECPITSameDayAmendment(t *testing.T) {
	asOf := timeline.MakeDate(2024, time.May, 15)
	s1 := timeline.MakeDate(2023, 1, 1)
	e1 := timeline.MakeDate(2023, 12, 31)
	fd := timeline.MakeDate(2024, time.March, 1)

	sel1 := SelectLatestSECPIT([]SECFiling{
		{StartDate: s1, EndDate: e1, FiledDate: fd, Form: "10-K", Accn: "0001-24-000010", ValueTicks: 100},
		{StartDate: s1, EndDate: e1, FiledDate: fd, Form: "10-K/A", Accn: "0001-24-000005", ValueTicks: 250},
	}, asOf)
	if len(sel1) != 1 || sel1[0].ValueTicks != 250 {
		t.Fatalf("expected 10-K/A to beat 10-K regardless of Accn, got %+v", sel1)
	}

	sel2 := SelectLatestSECPIT([]SECFiling{
		{StartDate: s1, EndDate: e1, FiledDate: fd, Form: "10-K/A", Accn: "0001-24-000005", ValueTicks: 250},
		{StartDate: s1, EndDate: e1, FiledDate: fd, Form: "10-K", Accn: "0001-24-000099", ValueTicks: 100},
	}, asOf)
	if len(sel2) != 1 || sel2[0].ValueTicks != 250 {
		t.Fatalf("expected earlier 10-K/A not to be overwritten by same-day 10-K, got %+v", sel2)
	}

	sel3 := SelectLatestSECPIT([]SECFiling{
		{StartDate: s1, EndDate: e1, FiledDate: fd, Form: "10-K/A", Accn: "0001-24-000020", ValueTicks: 330},
		{StartDate: s1, EndDate: e1, FiledDate: fd, Form: "10-K/A", Accn: "0001-24-000010", ValueTicks: 310},
	}, asOf)
	if len(sel3) != 1 || sel3[0].ValueTicks != 330 {
		t.Fatalf("expected higher Accn to win tie, got %+v", sel3)
	}

	sel4 := SelectLatestSECPIT([]SECFiling{
		{StartDate: s1, EndDate: e1, FiledDate: fd, ValueTicks: 111},
		{StartDate: s1, EndDate: e1, FiledDate: fd, ValueTicks: 222},
	}, asOf)
	if len(sel4) != 1 || sel4[0].ValueTicks != 222 {
		t.Fatalf("expected later slice index to win empty Form/Accn tie, got %+v", sel4)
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

func TestASTRA19MarketBarHasNoAdjCloseField(t *testing.T) {
	rt := reflect.TypeFor[MarketBar]()
	if _, found := rt.FieldByName("AdjClose"); found {
		t.Fatalf("pit.MarketBar must not expose backward-adjusted AdjClose")
	}
}

func TestAdjustSharesRejectsNonPositiveRatioAndHygieneHandlesOverflow(t *testing.T) {
	q, _ := fixed.QtyFromInt(100)
	start := timeline.MakeDate(2024, time.January, 1)
	mid := timeline.MakeDate(2024, time.February, 1)
	end := timeline.MakeDate(2024, time.March, 1)
	for _, sp := range []SplitEvent{
		{Date: mid, Num: 0, Den: 1},
		{Date: mid, Num: -2, Den: -1},
		{Date: mid, Num: 2, Den: 0},
		{Date: mid, Num: 2, Den: -1},
	} {
		if _, err := AdjustSharesForSplits(q, start, end, []SplitEvent{sp}); err == nil {
			t.Fatalf("AdjustSharesForSplits(%+v) expected error, got nil", sp)
		}
	}

	d := timeline.MakeDate(2024, time.July, 10)
	pHuge, err := fixed.PriceFromInt(10_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	pTiny, err := fixed.NewPrice(1)
	if err != nil {
		t.Fatal(err)
	}
	v100, _ := fixed.QtyFromInt(100)
	overflowUp := MarketBar{
		Date:        d,
		Market:      instrument.MarketKRXKOSPI,
		RawOpen:     pHuge,
		RawHigh:     pHuge,
		RawLow:      pHuge,
		RawClose:    pHuge,
		PrevClose:   pTiny,
		Volume:      v100,
		VerifiedRaw: true,
	}
	if got := CheckKRXBarHygiene(overflowUp, true); got != HygieneLimitUpLock {
		t.Fatalf("overflow gain on flat KRX bar = %s, want limit_up_lock", got)
	}
	if got := CheckKRXBarHygiene(overflowUp, false); got != HygieneOK {
		t.Fatalf("sell on overflow limit-up bar = %s, want ok", got)
	}
}

func TestCheckKRXBarHygieneETF(t *testing.T) {
	d := timeline.MakeDate(2026, time.May, 4)
	pBad, _ := fixed.PriceFromInt(35_003)
	pGood, _ := fixed.PriceFromInt(35_005)
	pPrev, _ := fixed.PriceFromInt(26_925)
	v, _ := fixed.QtyFromInt(100)
	badBar := MarketBar{Date: d, Symbol: "069500", Market: instrument.MarketKRXETF, RawOpen: pBad, RawHigh: pBad, RawLow: pBad, RawClose: pBad, PrevClose: pPrev, Volume: v, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(badBar, true); got != HygieneTickGridDistorted {
		t.Fatalf("ETF off-5-won tick = %s, want tick_grid_distorted", got)
	}
	lockBar := MarketBar{Date: d, Symbol: "069500", Market: instrument.MarketKRXETF, RawOpen: pGood, RawHigh: pGood, RawLow: pGood, RawClose: pGood, PrevClose: pPrev, Volume: v, VerifiedRaw: true}
	if got := CheckKRXBarHygiene(lockBar, true); got != HygieneLimitUpLock {
		t.Fatalf("ETF +30%% flat lock = %s, want limit_up_lock", got)
	}
}

func TestCanonicalMetricValue(t *testing.T) {
	v, exp, err := CanonicalMetricValue(300_000_000_000_000, 0)
	if err != nil || v != 300_000_000_000_000 || exp != 0 {
		t.Fatalf("300T KRW got (%d, %d, %v)", v, exp, err)
	}
	v, exp, err = CanonicalMetricValue(150, -2)
	if err != nil || v != 15 || exp != -1 {
		t.Fatalf("(150,-2) got (%d, %d, %v)", v, exp, err)
	}
	v, exp, err = CanonicalMetricValue(0, -4)
	if err != nil || v != 0 || exp != 0 {
		t.Fatalf("(0,-4) got (%d, %d, %v)", v, exp, err)
	}
	if _, _, err := CanonicalMetricValue(math.MinInt64, 0); !errors.Is(err, ErrInvalidMetricValue) {
		t.Fatalf("MinInt64 expected ErrInvalidMetricValue, got %v", err)
	}
	if _, _, err := CanonicalMetricValue(10, 1); !errors.Is(err, ErrInvalidMetricValue) {
		t.Fatalf("scaleExp=1 expected ErrInvalidMetricValue, got %v", err)
	}
	if _, _, err := CanonicalMetricValue(10, -9); !errors.Is(err, ErrInvalidMetricValue) {
		t.Fatalf("scaleExp=-9 expected ErrInvalidMetricValue, got %v", err)
	}
}

func TestFundamentalIndexPITRestatementAndOrdering(t *testing.T) {
	idx := NewFundamentalIndex()
	p2024Start := timeline.MakeDate(2024, time.January, 1)
	p2024End := timeline.MakeDate(2024, time.December, 31)
	p2025Start := timeline.MakeDate(2025, time.January, 1)
	p2025End := timeline.MakeDate(2025, time.December, 31)

	prelim := FundamentalRecord{
		Symbol: "005930", Metric: "REVENUE", PeriodStart: p2024Start, PeriodEnd: p2024End,
		ReportCode: "PRELIM", FilingID: "20250131000001", Unit: UnitKRW, Value: 300_000_000_000_000, ScaleExp: 0,
		AvailableTs: timeline.NewAvailableTs(timeline.MakeDate(2025, time.January, 31).KSTMarketCloseMicros()),
	}
	confirmed := FundamentalRecord{
		Symbol: "005930", Metric: "REVENUE", PeriodStart: p2024Start, PeriodEnd: p2024End,
		ReportCode: "11011", FilingID: "20250311000002", Unit: UnitKRW, Value: 300_870_903_000_000, ScaleExp: 0,
		AvailableTs: timeline.NewAvailableTs(timeline.MakeDate(2025, time.March, 11).KSTMarketCloseMicros()),
	}
	amend := FundamentalRecord{
		Symbol: "005930", Metric: "REVENUE", PeriodStart: p2024Start, PeriodEnd: p2024End,
		ReportCode: "11011_A", FilingID: "20250311000009", Unit: UnitKRW, Value: 301_000_000_000_000, ScaleExp: 0,
		AvailableTs: timeline.NewAvailableTs(timeline.MakeDate(2025, time.March, 11).KSTMarketCloseMicros()),
	}
	fy2025 := FundamentalRecord{
		Symbol: "005930", Metric: "REVENUE", PeriodStart: p2025Start, PeriodEnd: p2025End,
		ReportCode: "11011", FilingID: "20260312000001", Unit: UnitKRW, Value: 320_000_000_000_000, ScaleExp: 0,
		AvailableTs: timeline.NewAvailableTs(timeline.MakeDate(2026, time.March, 12).KSTMarketCloseMicros()),
	}
	for _, r := range []FundamentalRecord{fy2025, confirmed, prelim, amend} {
		if err := idx.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	stale := prelim
	stale.Value = 1
	if err := idx.Add(stale); err != nil {
		t.Fatal(err)
	}
	latest, ok := idx.Latest("005930", "REVENUE")
	if !ok || latest.Value != 320_000_000_000_000 {
		t.Fatalf("Latest = (%+v, %v)", latest, ok)
	}
	hist := idx.History("005930", "REVENUE")
	if len(hist) != 2 || hist[0].PeriodEnd != p2024End || hist[0].Value != 301_000_000_000_000 || hist[1].PeriodEnd != p2025End {
		t.Fatalf("unexpected History: %+v", hist)
	}
	hist[0].Value = -999
	hist2 := idx.History("005930", "REVENUE")
	if hist2[0].Value != 301_000_000_000_000 {
		t.Fatalf("History did not return defensive copy")
	}
}

func TestSeriesIndexPITRevisionAndMacroSymbol(t *testing.T) {
	idx := NewSeriesIndex()
	d1 := timeline.MakeDate(2026, time.January, 2)
	d2 := timeline.MakeDate(2026, time.January, 5)

	if err := idx.Add(SeriesRecord{
		Date: d2, Series: "USDKRW", Symbol: "", Unit: UnitIndex, Value: 145500, ScaleExp: -2,
		RevisionID: "r1", AvailableTs: timeline.NewAvailableTs(d2.KSTMarketCloseMicros()),
	}); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add(SeriesRecord{
		Date: d1, Series: "USDKRW", Symbol: "", Unit: UnitIndex, Value: 145000, ScaleExp: -2,
		RevisionID: "r1", AvailableTs: timeline.NewAvailableTs(d1.KSTMarketCloseMicros()),
	}); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add(SeriesRecord{
		Date: d1, Series: "USDKRW", Symbol: "", Unit: UnitIndex, Value: 145120, ScaleExp: -2,
		RevisionID: "r2", AvailableTs: timeline.NewAvailableTs(d1.KSTMarketCloseMicros() + 60_000_000),
	}); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add(SeriesRecord{
		Date: d1, Series: "USDKRW", Symbol: "", Unit: UnitIndex, Value: 140000, ScaleExp: -2,
		RevisionID: "r0", AvailableTs: timeline.NewAvailableTs(d1.KSTMarketCloseMicros()),
	}); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add(SeriesRecord{
		Date: d1, Series: "FLOW_FOREIGN_NET_KRW", Symbol: "005930", Unit: UnitKRW, Value: -500_000_000_000, ScaleExp: 0,
		RevisionID: "eod", AvailableTs: timeline.NewAvailableTs(d1.KSTMarketCloseMicros()),
	}); err != nil {
		t.Fatal(err)
	}

	latest, ok := idx.Latest("USDKRW", "")
	if !ok || latest.Date != d2 || latest.Value != 1455 || latest.ScaleExp != 0 {
		t.Fatalf("Latest macro = (%+v, %v)", latest, ok)
	}
	hist := idx.History("USDKRW", "")
	if len(hist) != 2 || hist[0].Date != d1 || hist[0].Value != 14512 || hist[0].ScaleExp != -1 {
		t.Fatalf("unexpected macro history: %+v", hist)
	}
	hist[0].Value = 1
	if idx.History("USDKRW", "")[0].Value != 14512 {
		t.Fatalf("SeriesIndex.History did not return defensive copy")
	}
	flow, ok := idx.Latest("FLOW_FOREIGN_NET_KRW", "005930")
	if !ok || flow.Value != -500_000_000_000 {
		t.Fatalf("Latest flow = (%+v, %v)", flow, ok)
	}
}
