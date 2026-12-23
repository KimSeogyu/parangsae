package instrument

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestKRXTickGridDetectsAdjustedPriceDistortion(t *testing.T) {
	d2024 := timeline.MakeDate(2024, time.July, 10)
	validP, _ := fixed.PriceFromInt(29_750)
	if !IsOnKRXTickGrid(validP, MarketKRXKOSPI, d2024) {
		t.Fatalf("29750 must be on 50-won KRX tick grid")
	}
	distortedP, _ := fixed.PriceFromInt(29_732)
	if IsOnKRXTickGrid(distortedP, MarketKRXKOSPI, d2024) {
		t.Fatalf("29732 must fail KRX tick grid check")
	}
	d2022 := timeline.MakeDate(2022, time.May, 10)
	if KRXTickSizeWon(15_000, MarketKRXKOSPI, d2022) != 50 {
		t.Fatalf("pre-2023 15000 KRW KOSPI tick must be 50")
	}
	if KRXTickSizeWon(150_000, MarketKRXKOSDAQ, d2022) != 100 {
		t.Fatalf("pre-2023 150000 KRW KOSDAQ tick must be 100")
	}
	if KRXTickSizeWon(15_000, MarketKRXKOSPI, d2024) != 10 {
		t.Fatalf("post-2023 15000 KRW tick must be 10")
	}
	if KRXPriceLimitBps(timeline.MakeDate(2015, time.June, 14)).Int64() != 1500 {
		t.Fatalf("pre-2015-06-15 KRX price limit must be 1500 bps")
	}
	if KRXPriceLimitBps(timeline.MakeDate(2015, time.June, 15)).Int64() != 3000 {
		t.Fatalf("2015-06-15+ KRX price limit must be 3000 bps")
	}
}

func TestKRXSellTaxBpsScheduleThrough2026AndBeyond(t *testing.T) {
	cases := []struct {
		market Market
		date   timeline.Date
		want   int64
	}{
		{MarketUS, timeline.MakeDate(2018, time.December, 28), 0},
		{MarketUS, timeline.MakeDate(2026, time.January, 2), 0},
		{MarketKRXKOSPI, timeline.MakeDate(2018, time.December, 28), 30},
		{MarketKRXKOSPI, timeline.MakeDate(2019, time.June, 2), 30},
		{MarketKRXKOSDAQ, timeline.MakeDate(2019, time.June, 2), 30},
		{MarketKRXKOSPI, timeline.MakeDate(2019, time.June, 3), 25},
		{MarketKRXKOSPI, timeline.MakeDate(2020, time.December, 30), 25},
		{MarketKRXKOSPI, timeline.MakeDate(2021, time.January, 4), 23},
		{MarketKRXKOSDAQ, timeline.MakeDate(2022, time.December, 29), 23},
		{MarketKRXKOSPI, timeline.MakeDate(2023, time.January, 2), 20},
		{MarketKRXKOSDAQ, timeline.MakeDate(2023, time.December, 28), 20},
		{MarketKRXKOSPI, timeline.MakeDate(2024, time.May, 2), 18},
		{MarketKRXKOSDAQ, timeline.MakeDate(2024, time.December, 30), 18},
		{MarketKRXKOSPI, timeline.MakeDate(2025, time.January, 2), 15},
		{MarketKRXKOSDAQ, timeline.MakeDate(2025, time.December, 30), 15},
		{MarketKRXKOSPI, timeline.MakeDate(2026, time.January, 1), 20},
		{MarketKRXKOSPI, timeline.MakeDate(2026, time.January, 2), 20},
		{MarketKRXKOSDAQ, timeline.MakeDate(2026, time.January, 2), 20},
		{MarketKRXKOSPI, timeline.MakeDate(2028, time.July, 3), 20},
		{MarketKRXKOSDAQ, timeline.MakeDate(2030, time.November, 15), 20},
	}
	for _, tc := range cases {
		got := KRXSellTaxBps(tc.market, tc.date).Int64()
		if got != tc.want {
			t.Fatalf("KRXSellTaxBps(market=%d, date=%s) = %d, want %d", tc.market, tc.date.ISO(), got, tc.want)
		}
	}
}

func TestCostScheduleValidationScalingAndMarketTax(t *testing.T) {
	var empty CostSchedule
	if !errors.Is(empty.Validate(), ErrMissingCosts) {
		t.Fatalf("expected ErrMissingCosts")
	}

	badMarket := CostSchedule{Explicit: true, Market: Market(99), BuyFeeBps: fixed.NewBps(2)}
	if !errors.Is(badMarket.Validate(), ErrInvalidMarket) {
		t.Fatalf("expected ErrInvalidMarket, got %v", badMarket.Validate())
	}

	zeroFriction := CostSchedule{Explicit: true, Market: MarketKRXKOSPI}
	if !errors.Is(zeroFriction.Validate(), ErrZeroFriction) {
		t.Fatalf("expected ErrZeroFriction, got %v", zeroFriction.Validate())
	}

	negCost := CostSchedule{Explicit: true, Market: MarketKRXKOSPI, BuyFeeBps: fixed.NewBps(-1), SlippageBps: fixed.NewBps(5)}
	if !errors.Is(negCost.Validate(), ErrInvalidCost) {
		t.Fatalf("expected ErrInvalidCost for negative fee, got %v", negCost.Validate())
	}

	zeroBps := fixed.NewBps(0)
	krxZeroTax := DefaultKRXSchedule(MarketKRXKOSPI)
	krxZeroTax.SellTaxOverride = &zeroBps
	if !errors.Is(krxZeroTax.Validate(), ErrInvalidCost) {
		t.Fatalf("expected ErrInvalidCost for zero KRX SellTaxOverride, got %v", krxZeroTax.Validate())
	}

	usZeroTax := CostSchedule{
		Explicit:        true,
		Market:          MarketUS,
		SlippageBps:     fixed.NewBps(5),
		SellTaxOverride: &zeroBps,
	}
	if err := usZeroTax.Validate(); err != nil {
		t.Fatalf("expected US zero tax override to pass, got %v", err)
	}

	s := DefaultKRXSchedule(MarketKRXKOSPI)
	if err := s.Validate(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if s.SellTaxBpsForMarket(0, timeline.MakeDate(2024, time.May, 1)).Int64() != 18 {
		t.Fatalf("2024 fallback market KRX sell tax must be 18 bps")
	}
	if s.SellTaxBpsForMarket(MarketKRXKOSDAQ, timeline.MakeDate(2025, time.May, 1)).Int64() != 15 {
		t.Fatalf("2025 KOSDAQ sell tax must be 15 bps")
	}
	if s.SellTaxBpsForMarket(MarketKRXKOSPI, timeline.MakeDate(2026, time.May, 4)).Int64() != 20 {
		t.Fatalf("2026 KOSPI sell tax must be 20 bps")
	}
	if s.SellTaxBpsForMarket(MarketUS, timeline.MakeDate(2026, time.May, 4)).Int64() != 0 {
		t.Fatalf("MarketUS sell tax must be 0 bps")
	}

	override := fixed.NewBps(12)
	withOverride := s
	withOverride.SellTaxOverride = &override
	if err := withOverride.Validate(); err != nil {
		t.Fatalf("unexpected override validate err: %v", err)
	}
	scaled, err := withOverride.Scaled(2)
	if err != nil {
		t.Fatalf("Scaled(2) failed: %v", err)
	}
	if scaled.BuyFeeBps.Int64() != 4 || scaled.SellFeeBps.Int64() != 4 || scaled.SlippageBps.Int64() != 20 {
		t.Fatalf("unexpected scaled costs: %+v", scaled)
	}
	if scaled.SellTaxOverride == nil || scaled.SellTaxOverride.Int64() != 24 || scaled.SellTaxOverride == withOverride.SellTaxOverride {
		t.Fatalf("SellTaxOverride must be scaled into an independent copy")
	}
	if _, err := s.Scaled(0); !errors.Is(err, ErrInvalidCost) {
		t.Fatalf("Scaled(0) must return ErrInvalidCost, got %v", err)
	}
	if _, err := s.Scaled(-2); !errors.Is(err, ErrInvalidCost) {
		t.Fatalf("Scaled(-2) must return ErrInvalidCost, got %v", err)
	}
	huge := CostSchedule{Explicit: true, Market: MarketKRXKOSPI, SlippageBps: fixed.NewBps(math.MaxInt64)}
	if _, err := huge.Scaled(2); !errors.Is(err, fixed.ErrOverflow) {
		t.Fatalf("Scaled overflow must return fixed.ErrOverflow, got %v", err)
	}
}

func TestKRXCalendar2015To2030HolidaysSubstitutesAndExRights(t *testing.T) {
	var zero timeline.Date
	if IsKRXTradingDay(zero) {
		t.Fatalf("zero date must not be a KRX trading day")
	}
	if !AddKRXTradingDays(zero, 2).IsZero() || !PrevOrSameKRXTradingDay(zero).IsZero() || !NextOrSameKRXTradingDay(zero).IsZero() || !KRXExRightsDate(zero).IsZero() {
		t.Fatalf("zero date calendar helpers must return zero date")
	}

	for _, ymd := range krxSpecialClosures2013To2030 {
		d := timeline.MakeDate(ymd/10000, time.Month((ymd/100)%100), ymd%100)
		if IsKRXTradingDay(d) {
			t.Fatalf("special closure %s must be closed", d.ISO())
		}
	}

	closedDates := []string{
		"2016-12-30",
		"2017-10-06",
		"2017-12-29",
		"2021-08-16",
		"2021-10-04",
		"2021-10-11",
		"2022-09-12",
		"2022-10-10",
		"2022-12-30",
		"2023-01-24",
		"2023-05-29",
		"2023-10-02",
		"2023-12-29",
		"2024-02-09",
		"2024-02-12",
		"2024-04-10",
		"2024-05-01",
		"2024-05-06",
		"2024-05-15",
		"2024-09-16",
		"2024-09-17",
		"2024-09-18",
		"2024-10-01",
		"2024-12-31",
		"2025-01-27",
		"2025-01-28",
		"2025-01-29",
		"2025-01-30",
		"2025-03-03",
		"2025-05-05",
		"2025-05-06",
		"2025-06-03",
		"2025-10-06",
		"2025-10-07",
		"2025-10-08",
		"2025-10-09",
		"2025-12-31",
		"2026-02-16",
		"2026-02-17",
		"2026-02-18",
		"2026-03-02",
		"2026-05-01",
		"2026-05-25",
		"2026-06-03",
		"2026-08-17",
		"2026-09-24",
		"2026-09-25",
		"2026-10-05",
		"2027-12-27",
		"2028-10-02",
		"2028-10-03",
		"2028-10-04",
		"2028-10-05",
		"2028-12-29",
		"1990-10-09",
		"2013-10-09",
		"2031-03-03",
		"2034-12-29",
	}
	for _, s := range closedDates {
		d, err := timeline.ParseDate(s)
		if err != nil {
			t.Fatal(err)
		}
		if IsKRXTradingDay(d) {
			t.Fatalf("expected KRX closed on %s", s)
		}
	}

	openDates := []string{
		"2012-10-09",
		"2015-03-02",
		"2017-12-28",
		"2020-03-02",
		"2022-05-09",
		"2022-12-26",
		"2023-01-02",
		"2023-01-25",
		"2023-12-28",
		"2025-05-07",
		"2028-10-06",
		"2028-12-28",
	}
	for _, s := range openDates {
		d, err := timeline.ParseDate(s)
		if err != nil {
			t.Fatal(err)
		}
		if !IsKRXTradingDay(d) {
			t.Fatalf("expected KRX open on %s", s)
		}
	}

	chuseokFri := timeline.MakeDate(2024, time.September, 13)
	if got := AddKRXTradingDays(chuseokFri, 2); got.ISO() != "2024-09-20" {
		t.Fatalf("T+2 across 2024 Chuseok = %s, want 2024-09-20", got.ISO())
	}
	if got := PrevOrSameKRXTradingDay(timeline.MakeDate(2024, time.June, 30)); got.ISO() != "2024-06-28" {
		t.Fatalf("PrevOrSameKRXTradingDay(2024-06-30) = %s, want 2024-06-28", got.ISO())
	}
	if got := NextOrSameKRXTradingDay(timeline.MakeDate(2024, time.June, 29)); got.ISO() != "2024-07-01" {
		t.Fatalf("NextOrSameKRXTradingDay(2024-06-29) = %s, want 2024-07-01", got.ISO())
	}
	if got := KRXExRightsDate(timeline.MakeDate(2024, time.June, 26)); got.ISO() != "2024-06-25" {
		t.Fatalf("KRXExRightsDate(2024-06-26) = %s, want 2024-06-25", got.ISO())
	}
	if got := KRXExRightsDate(timeline.MakeDate(2024, time.June, 30)); got.ISO() != "2024-06-27" {
		t.Fatalf("KRXExRightsDate(2024-06-30) = %s, want 2024-06-27", got.ISO())
	}
	if got := KRXExRightsDate(timeline.MakeDate(2024, time.December, 31)); got.ISO() != "2024-12-27" {
		t.Fatalf("KRXExRightsDate(2024-12-31) = %s, want 2024-12-27", got.ISO())
	}
}

func TestNYSECalendarPureArithmeticAndSpecialClosures(t *testing.T) {
	var zero timeline.Date
	if IsNYSETradingDay(zero) || !AddNYSETradingDays(zero, 1).IsZero() {
		t.Fatalf("zero date NYSE guards failed")
	}

	closed := []string{
		"1998-01-19",
		"2012-10-29",
		"2012-10-30",
		"2018-03-30",
		"2018-12-05",
		"2020-07-03",
		"2021-07-05",
		"2021-12-24",
		"2022-06-20",
		"2022-12-26",
		"2023-01-02",
		"2024-02-19",
		"2024-03-29",
		"2024-05-27",
		"2024-09-02",
		"2024-11-28",
		"2025-01-09",
		"2025-04-18",
		"2026-04-03",
		"2027-06-18",
	}
	for _, s := range closed {
		d, err := timeline.ParseDate(s)
		if err != nil {
			t.Fatal(err)
		}
		if IsNYSETradingDay(d) {
			t.Fatalf("expected NYSE closed on %s", s)
		}
	}

	open := []string{
		"1997-01-20",
		"2021-06-18",
		"2021-12-31",
		"2024-12-31",
	}
	for _, s := range open {
		d, err := timeline.ParseDate(s)
		if err != nil {
			t.Fatal(err)
		}
		if !IsNYSETradingDay(d) {
			t.Fatalf("expected NYSE open on %s", s)
		}
	}

	if got := AddNYSETradingDays(timeline.MakeDate(2025, time.January, 8), 1); got.ISO() != "2025-01-10" {
		t.Fatalf("AddNYSETradingDays across 2025-01-09 = %s, want 2025-01-10", got.ISO())
	}
}

func TestKRX2026ConstitutionDayAndSubstitutes(t *testing.T) {
	if !IsKRXTradingDay(timeline.MakeDate(2025, time.July, 17)) {
		t.Fatalf("2025-07-17 must remain open prior to July 2026 restoration")
	}
	for _, closedISO := range []string{
		"2026-07-17",
		"2027-07-19",
		"2028-07-17",
		"2029-07-17",
		"2030-07-17",
		"2031-07-17",
		"2032-07-19",
		"2033-07-18",
	} {
		d, err := timeline.ParseDate(closedISO)
		if err != nil {
			t.Fatal(err)
		}
		if IsKRXTradingDay(d) {
			t.Fatalf("expected KRX closed on restored Constitution Day / substitute %s", closedISO)
		}
	}
	if got := AddKRXTradingDays(timeline.MakeDate(2026, time.July, 15), 2); got.ISO() != "2026-07-20" {
		t.Fatalf("AddKRXTradingDays(2026-07-15, 2) = %s, want 2026-07-20", got.ISO())
	}
	if got := KRXExRightsDate(timeline.MakeDate(2026, time.July, 20)); got.ISO() != "2026-07-16" {
		t.Fatalf("KRXExRightsDate(2026-07-20) = %s, want 2026-07-16", got.ISO())
	}
	if !IsKRXTradingDay(timeline.MakeDate(2014, time.July, 17)) {
		t.Fatalf("2014-07-17 fallback pre-2026 must remain open")
	}
}

func TestKRXExRightsBasePriceAndTradeSellTaxBps(t *testing.T) {
	exDate := timeline.MakeDate(2024, time.July, 10)
	zeroP, _ := fixed.NewPrice(0)
	p50k, _ := fixed.PriceFromInt(50_000)
	p35k, _ := fixed.PriceFromInt(35_000)

	if _, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: zeroP, IssuePrice: p35k, Num: 1, Den: 4, Market: MarketKRXKOSPI, ExDate: exDate}); ok {
		t.Fatalf("expected false when prevClose == 0")
	}
	if _, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: p50k, IssuePrice: p35k, Num: 0, Den: 4, Market: MarketKRXKOSPI, ExDate: exDate}); ok {
		t.Fatalf("expected false when num <= 0")
	}
	if _, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: p50k, IssuePrice: p35k, Num: 1, Den: -2, Market: MarketKRXKOSPI, ExDate: exDate}); ok {
		t.Fatalf("expected false when den <= 0")
	}

	gotExact, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: p50k, IssuePrice: p35k, Num: 1, Den: 4, Market: MarketKRXKOSPI, ExDate: exDate})
	if !ok || gotExact.Ticks() != 47_000*fixed.Scale || !IsOnKRXTickGrid(gotExact, MarketKRXKOSPI, exDate) {
		t.Fatalf("gotExact = (%d, %v), want 47,000 KRW on grid", gotExact.Ticks(), ok)
	}

	p29900, _ := fixed.PriceFromInt(29_900)
	p20000, _ := fixed.PriceFromInt(20_000)
	gotMid, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: p29900, IssuePrice: p20000, Num: 1, Den: 3, Market: MarketKRXKOSPI, ExDate: exDate})
	if !ok || gotMid.Ticks() != 27_450*fixed.Scale {
		t.Fatalf("half-up midpoint 27425 got %d, want 27450*Scale", gotMid.Ticks())
	}

	p29899, _ := fixed.PriceFromInt(29_899)
	gotBelow, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: p29899, IssuePrice: p20000, Num: 1, Den: 3, Market: MarketKRXKOSPI, ExDate: exDate})
	if !ok || gotBelow.Ticks() != 27_400*fixed.Scale {
		t.Fatalf("below-midpoint 27424.25 got %d, want 27400*Scale", gotBelow.Ticks())
	}

	p19980, _ := fixed.PriceFromInt(19_980)
	gotBoundary, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: p20000, IssuePrice: p19980, Num: 1, Den: 4, Market: MarketKRXKOSPI, ExDate: exDate})
	if !ok || gotBoundary.Ticks() != 20_000*fixed.Scale || !IsOnKRXTickGrid(gotBoundary, MarketKRXKOSPI, exDate) {
		t.Fatalf("tier boundary 19996 -> 20000 got (%d, %v)", gotBoundary.Ticks(), ok)
	}

	gotBonus, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: p50k, IssuePrice: zeroP, Num: 1, Den: 1, Market: MarketKRXKOSPI, ExDate: exDate})
	if !ok || gotBonus.Ticks() != 25_000*fixed.Scale {
		t.Fatalf("1:1 bonus issue got (%d, %v), want 25000*Scale", gotBonus.Ticks(), ok)
	}

	gotHuge, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: p50k, IssuePrice: p35k, Num: math.MaxInt64, Den: math.MaxInt64, Market: MarketKRXKOSPI, ExDate: exDate})
	if !ok || gotHuge.Ticks() != 42_500*fixed.Scale {
		t.Fatalf("MaxInt64 num/den overflow guard got (%d, %v), want 42500*Scale", gotHuge.Ticks(), ok)
	}

	if got := KRXTradeSellTaxBps(MarketKRXKOSPI, timeline.MakeDate(2025, time.December, 26)).Int64(); got != 15 {
		t.Fatalf("trade 2025-12-26 (settles 2025-12-30) tax = %d, want 15", got)
	}
	if got := KRXTradeSellTaxBps(MarketKRXKOSPI, timeline.MakeDate(2025, time.December, 29)).Int64(); got != 20 {
		t.Fatalf("trade 2025-12-29 (settles 2026-01-02) tax = %d, want 20", got)
	}
	if got := KRXTradeSellTaxBps(MarketKRXKOSDAQ, timeline.MakeDate(2024, time.December, 26)).Int64(); got != 18 {
		t.Fatalf("trade 2024-12-26 (settles 2024-12-30) tax = %d, want 18", got)
	}
	if got := KRXTradeSellTaxBps(MarketKRXKOSDAQ, timeline.MakeDate(2024, time.December, 27)).Int64(); got != 15 {
		t.Fatalf("trade 2024-12-27 (settles 2025-01-02) tax = %d, want 15", got)
	}
	if got := KRXTradeSellTaxBps(MarketUS, timeline.MakeDate(2025, time.December, 29)).Int64(); got != 0 {
		t.Fatalf("MarketUS trade tax = %d, want 0", got)
	}
}

func TestSellTaxBpsForMarketPreventsUSZeroOverrideBypassOnKRX(t *testing.T) {
	zeroBps := fixed.NewBps(0)
	negBps := fixed.NewBps(-5)
	posOverride := fixed.NewBps(12)
	d2026 := timeline.MakeDate(2026, time.May, 4)

	usZero := CostSchedule{
		Explicit:        true,
		Market:          MarketUS,
		BuyFeeBps:       fixed.NewBps(1),
		SellTaxOverride: &zeroBps,
	}
	if err := usZero.Validate(); err != nil {
		t.Fatalf("expected US zero override schedule to validate, got %v", err)
	}
	if got := usZero.SellTaxBpsForMarket(MarketKRXKOSPI, d2026).Int64(); got != 20 {
		t.Fatalf("US zero override on KOSPI 2026-05-04 = %d bps, want 20 bps", got)
	}
	if got := usZero.SellTaxBpsForMarket(MarketKRXKOSDAQ, timeline.MakeDate(2025, time.May, 1)).Int64(); got != 15 {
		t.Fatalf("US zero override on KOSDAQ 2025-05-01 = %d bps, want 15 bps", got)
	}
	if got := usZero.SellTaxBpsForMarket(MarketUS, d2026).Int64(); got != 0 {
		t.Fatalf("US zero override on US = %d bps, want 0 bps", got)
	}

	scaled, err := usZero.Scaled(2)
	if err != nil {
		t.Fatalf("Scaled(2) failed: %v", err)
	}
	if got := scaled.SellTaxBpsForMarket(MarketKRXKOSPI, d2026).Int64(); got != 20 {
		t.Fatalf("Scaled US zero override on KOSPI 2026-05-04 = %d bps, want 20 bps", got)
	}

	usNeg := CostSchedule{
		Explicit:        true,
		Market:          MarketUS,
		BuyFeeBps:       fixed.NewBps(1),
		SellTaxOverride: &negBps,
	}
	if got := usNeg.SellTaxBpsForMarket(MarketKRXKOSPI, d2026).Int64(); got != 20 {
		t.Fatalf("US negative override on KOSPI 2026-05-04 = %d bps, want 20 bps", got)
	}

	usPos := CostSchedule{
		Explicit:        true,
		Market:          MarketUS,
		BuyFeeBps:       fixed.NewBps(1),
		SellTaxOverride: &posOverride,
	}
	if got := usPos.SellTaxBpsForMarket(MarketKRXKOSPI, d2026).Int64(); got != 12 {
		t.Fatalf("positive override on KOSPI = %d bps, want 12 bps", got)
	}
}

func TestMarketKRXETFTickGridAndZeroSellTax(t *testing.T) {
	pre := timeline.MakeDate(2023, time.December, 8)
	post := timeline.MakeDate(2023, time.December, 11)
	d2026 := timeline.MakeDate(2026, time.May, 4)

	if !IsKRXExchangeMarket(MarketKRXETF) || isKRXMarket(MarketKRXETF) {
		t.Fatalf("MarketKRXETF must be an exchange market without equity STT floor")
	}
	if got := KRXTickSizeWon(1_500, MarketKRXETF, pre); got != 5 {
		t.Fatalf("pre-2023-12-11 ETF 1500 won tick = %d, want 5", got)
	}
	if got := KRXTickSizeWon(1_500, MarketKRXETF, post); got != 1 {
		t.Fatalf("post-2023-12-11 ETF 1500 won tick = %d, want 1", got)
	}
	if got := KRXTickSizeWon(35_000, MarketKRXETF, d2026); got != 5 {
		t.Fatalf("2026 ETF 35000 won tick = %d, want 5", got)
	}
	pBad, _ := fixed.NewPrice(35_003 * fixed.Scale)
	pGood, _ := fixed.NewPrice(35_005 * fixed.Scale)
	if IsOnKRXTickGrid(pBad, MarketKRXETF, d2026) {
		t.Fatalf("35003 must fail KRX ETF 5-won tick grid")
	}
	if !IsOnKRXTickGrid(pGood, MarketKRXETF, d2026) {
		t.Fatalf("35005 must pass KRX ETF 5-won tick grid")
	}
	if got := KRXSellTaxBps(MarketKRXETF, d2026).Int64(); got != 0 {
		t.Fatalf("KRX ETF sell tax = %d bps, want 0", got)
	}
	sched := DefaultKRXSchedule(MarketKRXETF)
	if err := sched.Validate(); err != nil {
		t.Fatalf("ETF cost schedule validate failed: %v", err)
	}
	if got := sched.SellTaxBpsForMarket(MarketKRXETF, d2026).Int64(); got != 0 {
		t.Fatalf("ETF schedule sell tax = %d bps, want 0", got)
	}
	zero := fixed.NewBps(0)
	schedZero := CostSchedule{Explicit: true, Market: MarketKRXETF, BuyFeeBps: fixed.NewBps(1), SellTaxOverride: &zero}
	if err := schedZero.Validate(); err != nil {
		t.Fatalf("ETF explicit 0bps override must validate: %v", err)
	}
}
