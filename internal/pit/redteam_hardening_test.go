package pit

import (
	"errors"
	"testing"
	"time"

	"parangsae/internal/timeline"
)

func TestHardening_DisclosureSupersedeCrossSymbolAndOlderTsRejected(t *testing.T) {
	idxCross := NewDisclosureIndex()
	if err := idxCross.Add(DisclosureRecord{
		RceptNo:     "20240101000001",
		StockCode:   "005930",
		AvailableTs: timeline.NewAvailableTs(100),
	}); err != nil {
		t.Fatal(err)
	}
	if err := idxCross.Add(DisclosureRecord{
		RceptNo:     "20240102000002",
		Supersedes:  "20240101000001",
		StockCode:   "000660",
		AvailableTs: timeline.NewAvailableTs(200),
	}); !errors.Is(err, ErrInvalidSupersedes) {
		t.Fatalf("expected ErrInvalidSupersedes on cross-symbol supersede, got %v", err)
	}
	act := idxCross.Active()
	if len(act) != 1 || act[0].RceptNo != "20240101000001" {
		t.Fatalf("cross-symbol failure mutated active disclosures: %+v", act)
	}

	idxOrder := NewDisclosureIndex()
	if err := idxOrder.Add(DisclosureRecord{
		RceptNo:     "NEW_200",
		StockCode:   "005930",
		AvailableTs: timeline.NewAvailableTs(200),
	}); err != nil {
		t.Fatal(err)
	}
	if err := idxOrder.Add(DisclosureRecord{
		RceptNo:     "OLD_100",
		Supersedes:  "NEW_200",
		StockCode:   "005930",
		AvailableTs: timeline.NewAvailableTs(100),
	}); !errors.Is(err, ErrInvalidSupersedes) {
		t.Fatalf("expected ErrInvalidSupersedes when older AvailableTs supersedes newer, got %v", err)
	}
}

func TestHardening_SECPITFundamentalAndSeriesDeterminismAndUnitGuard(t *testing.T) {
	asOf := timeline.MakeDate(2024, time.May, 15)
	s1 := timeline.MakeDate(2023, 1, 1)
	e1 := timeline.MakeDate(2023, 12, 31)
	fd := timeline.MakeDate(2024, time.March, 1)
	fA := SECFiling{StartDate: s1, EndDate: e1, FiledDate: fd, Form: "10-K", Accn: "0001-24-000001", ValueTicks: 100}
	fB := SECFiling{StartDate: s1, EndDate: e1, FiledDate: fd, Form: "10-K", Accn: "0001-24-000001", ValueTicks: 999}
	r1 := SelectLatestSECPIT([]SECFiling{fA, fB}, asOf)
	r2 := SelectLatestSECPIT([]SECFiling{fB, fA}, asOf)
	if len(r1) != 1 || len(r2) != 1 || r1[0].ValueTicks != r2[0].ValueTicks {
		t.Fatalf("SelectLatestSECPIT order-dependent on ties: r1=%+v r2=%+v", r1, r2)
	}

	av := timeline.NewAvailableTs(timeline.MakeDate(2024, time.March, 15).KSTMarketCloseMicros())
	fIdx1 := NewFundamentalIndex()
	fIdx2 := NewFundamentalIndex()
	rec1 := FundamentalRecord{Symbol: "005930", Metric: "REV", PeriodStart: s1, PeriodEnd: e1, ReportCode: "11011", FilingID: "F1", Unit: UnitKRW, Value: 100, AvailableTs: av}
	rec2 := FundamentalRecord{Symbol: "005930", Metric: "REV", PeriodStart: s1, PeriodEnd: e1, ReportCode: "11011", FilingID: "F1", Unit: UnitKRW, Value: 200, AvailableTs: av}
	if err := fIdx1.Add(rec1); err != nil {
		t.Fatal(err)
	}
	if err := fIdx1.Add(rec2); err != nil {
		t.Fatal(err)
	}
	if err := fIdx2.Add(rec2); err != nil {
		t.Fatal(err)
	}
	if err := fIdx2.Add(rec1); err != nil {
		t.Fatal(err)
	}
	l1, _ := fIdx1.Latest("005930", "REV")
	l2, _ := fIdx2.Latest("005930", "REV")
	if l1.Value != l2.Value {
		t.Fatalf("FundamentalIndex order-dependent on tie: %d vs %d", l1.Value, l2.Value)
	}
	recBadUnit := rec1
	recBadUnit.Unit = UnitUSD
	if err := fIdx1.Add(recBadUnit); !errors.Is(err, ErrInvalidMetricUnit) {
		t.Fatalf("expected ErrInvalidMetricUnit on unit overwrite in FundamentalIndex, got %v", err)
	}

	sIdx1 := NewSeriesIndex()
	sIdx2 := NewSeriesIndex()
	sr1 := SeriesRecord{Date: e1, Series: "VKOSPI", Unit: UnitIndex, Value: 1500, ScaleExp: -2, RevisionID: "r1", AvailableTs: av}
	sr2 := SeriesRecord{Date: e1, Series: "VKOSPI", Unit: UnitIndex, Value: 1800, ScaleExp: -2, RevisionID: "r1", AvailableTs: av}
	if err := sIdx1.Add(sr1); err != nil {
		t.Fatal(err)
	}
	if err := sIdx1.Add(sr2); err != nil {
		t.Fatal(err)
	}
	if err := sIdx2.Add(sr2); err != nil {
		t.Fatal(err)
	}
	if err := sIdx2.Add(sr1); err != nil {
		t.Fatal(err)
	}
	sl1, _ := sIdx1.Latest("VKOSPI", "")
	sl2, _ := sIdx2.Latest("VKOSPI", "")
	if sl1.Value != sl2.Value {
		t.Fatalf("SeriesIndex order-dependent on tie: %d vs %d", sl1.Value, sl2.Value)
	}
	srBadUnit := sr1
	srBadUnit.Unit = UnitBps
	if err := sIdx1.Add(srBadUnit); !errors.Is(err, ErrInvalidMetricUnit) {
		t.Fatalf("expected ErrInvalidMetricUnit on unit overwrite in SeriesIndex, got %v", err)
	}
}
