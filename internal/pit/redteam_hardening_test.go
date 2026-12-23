package pit

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/timeline"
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

func TestR2_01_CausalDeepCloneValueAndPtrDisclosureRecord(t *testing.T) {
	ts := timeline.Timestamps{
		Event:     timeline.NewEventTs(1000),
		Available: timeline.NewAvailableTs(1000),
		Received:  timeline.NewReceivedTs(1000),
	}
	valRec := DisclosureRecord{
		RceptNo:     "20260101000001",
		StockCode:   "005930",
		EventTs:     ts.Event,
		AvailableTs: ts.Available,
		Payload:     map[string]any{"k": "orig"},
	}
	ptrRec := &DisclosureRecord{
		RceptNo:     "20260101000002",
		StockCode:   "005930",
		EventTs:     ts.Event,
		AvailableTs: ts.Available,
		Payload:     map[string]any{"k": "ptr_orig"},
	}
	var nilPtr *DisclosureRecord

	stream, err := timeline.NewStream([]timeline.Fact{
		{TS: ts, Seq: 1, Symbol: "005930", Kind: timeline.FactDisclosure, Payload: valRec},
		{TS: ts, Seq: 2, Symbol: "005930", Kind: timeline.FactDisclosure, Payload: ptrRec},
		{TS: ts, Seq: 3, Symbol: "005930", Kind: timeline.FactDisclosure, Payload: nilPtr},
	})
	if err != nil {
		t.Fatal(err)
	}
	valRec.Payload.(map[string]any)["k"] = "MUTATED_INPUT"
	ptrRec.Payload.(map[string]any)["k"] = "MUTATED_PTR_INPUT"

	dec := timeline.NewDecisionTime(1000)
	slice1 := stream.CausalSlice(dec)
	if len(slice1) != 3 {
		t.Fatalf("expected 3 facts, got %d", len(slice1))
	}
	gotVal, ok := slice1[0].Value().Payload.(DisclosureRecord)
	if !ok {
		t.Fatalf("expected value DisclosureRecord, got %T", slice1[0].Value().Payload)
	}
	if gotVal.Payload.(map[string]any)["k"] != "orig" {
		t.Fatalf("input mutation leaked into stream: got %v", gotVal.Payload)
	}
	gotVal.Payload.(map[string]any)["k"] = "CORRUPTED"

	gotPtr, ok := slice1[1].Value().Payload.(*DisclosureRecord)
	if !ok || gotPtr == nil {
		t.Fatalf("expected non-nil *DisclosureRecord, got %T", slice1[1].Value().Payload)
	}
	if gotPtr.Payload.(map[string]any)["k"] != "ptr_orig" {
		t.Fatalf("ptr input mutation leaked into stream: got %v", gotPtr.Payload)
	}
	gotPtr.Payload.(map[string]any)["k"] = "PTR_CORRUPTED"

	gotNil, ok := slice1[2].Value().Payload.(*DisclosureRecord)
	if !ok || gotNil != nil {
		t.Fatalf("expected typed nil *DisclosureRecord, got %T %v", slice1[2].Value().Payload, gotNil)
	}

	slice2 := stream.CausalSlice(dec)
	if v := slice2[0].Value().Payload.(DisclosureRecord).Payload.(map[string]any)["k"]; v != "orig" {
		t.Fatalf("CausalSlice value mutation leaked into stream: got %v want orig", v)
	}
	if v := slice2[1].Value().Payload.(*DisclosureRecord).Payload.(map[string]any)["k"]; v != "ptr_orig" {
		t.Fatalf("CausalSlice ptr mutation leaked into stream: got %v want ptr_orig", v)
	}

	idx := NewDisclosureIndex()
	if err := idx.Add(gotVal); err != nil {
		t.Fatal(err)
	}
	gotVal.Payload.(map[string]any)["k"] = "AFTER_ADD"
	act := idx.Active()
	if act[0].Payload.(map[string]any)["k"] != "CORRUPTED" {
		t.Fatalf("DisclosureIndex.Add aliased caller map: got %v", act[0].Payload)
	}
	act[0].Payload.(map[string]any)["k"] = "AFTER_ACTIVE"
	if idx.Active()[0].Payload.(map[string]any)["k"] != "CORRUPTED" {
		t.Fatalf("DisclosureIndex.Active aliased internal map")
	}
}

func TestR2_08_OutOfOrderSupersedeMonotonicityAndTransitiveCrossSymbol(t *testing.T) {
	idxTime := NewDisclosureIndex()
	if err := idxTime.Add(DisclosureRecord{
		RceptNo:     "CHILD_OLD",
		Supersedes:  "PARENT_NEW",
		StockCode:   "005930",
		AvailableTs: timeline.NewAvailableTs(100),
	}); err != nil {
		t.Fatal(err)
	}
	if err := idxTime.Add(DisclosureRecord{
		RceptNo:     "PARENT_NEW",
		StockCode:   "005930",
		AvailableTs: timeline.NewAvailableTs(200),
	}); !errors.Is(err, ErrInvalidSupersedes) {
		t.Fatalf("out-of-order parent newer than child must fail with ErrInvalidSupersedes, got %v", err)
	}

	idxTrans1 := NewDisclosureIndex()
	if err := idxTrans1.Add(DisclosureRecord{
		RceptNo:     "P1",
		StockCode:   "000660",
		AvailableTs: timeline.NewAvailableTs(100),
	}); err != nil {
		t.Fatal(err)
	}
	if err := idxTrans1.Add(DisclosureRecord{
		RceptNo:     "M1",
		Supersedes:  "P1",
		StockCode:   "",
		AvailableTs: timeline.NewAvailableTs(200),
	}); err != nil {
		t.Fatal(err)
	}
	if err := idxTrans1.Add(DisclosureRecord{
		RceptNo:     "C1",
		Supersedes:  "M1",
		StockCode:   "005930",
		AvailableTs: timeline.NewAvailableTs(300),
	}); !errors.Is(err, ErrInvalidSupersedes) {
		t.Fatalf("transitive cross-symbol 005930 -> '' -> 000660 must fail with ErrInvalidSupersedes, got %v", err)
	}

	idxTrans2 := NewDisclosureIndex()
	if err := idxTrans2.Add(DisclosureRecord{
		RceptNo:     "P2",
		StockCode:   "000660",
		AvailableTs: timeline.NewAvailableTs(100),
	}); err != nil {
		t.Fatal(err)
	}
	if err := idxTrans2.Add(DisclosureRecord{
		RceptNo:     "C2",
		Supersedes:  "M2",
		StockCode:   "005930",
		AvailableTs: timeline.NewAvailableTs(300),
	}); err != nil {
		t.Fatal(err)
	}
	if err := idxTrans2.Add(DisclosureRecord{
		RceptNo:     "M2",
		Supersedes:  "P2",
		StockCode:   "",
		AvailableTs: timeline.NewAvailableTs(200),
	}); !errors.Is(err, ErrInvalidSupersedes) {
		t.Fatalf("middle-node bridge linking 005930 -> '' -> 000660 must fail with ErrInvalidSupersedes, got %v", err)
	}
}
