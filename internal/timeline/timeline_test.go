package timeline

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
	"unsafe"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func mustInt128(n int64) fixed.Int128 {
	v, err := fixed.Int128FromInt(n)
	if err != nil {
		panic(err)
	}
	return v
}

func TestFactLayoutSizeAndHeaderSize(t *testing.T) {
	if got := unsafe.Sizeof(Timestamps{}); got != 32 {
		t.Fatalf("Timestamps size = %d, want 32", got)
	}
	if got := unsafe.Sizeof(Fact{}); got > 144 {
		t.Fatalf("Fact size = %d, want <= 144", got)
	}
}

func TestCausalGateBlocksFutureAndPanicsOnZeroValue(t *testing.T) {
	obs := NewObservation(Timestamps{
		SourceEvent:     100,
		SourceAvailable: 200,
		LocalReceived:   210,
		IngestSeq:       1,
	}, "DART-001")

	if _, ok := obs.CausalAt(NewDecisionTime(199)); ok {
		t.Fatalf("expected future observation to be blocked")
	}
	c, ok := obs.CausalAt(NewDecisionTime(200))
	if !ok || c.Value() != "DART-001" || c.Available().Micros() != 200 || c.AvailableTs() != 200 {
		t.Fatalf("expected observation at exact boundary to pass")
	}
	var marker interface{ CausalMarker() } = c
	marker.CausalMarker()
	if obs.Timestamps().SourceEvent != 100 {
		t.Fatalf("unexpected timestamps: %+v", obs.Timestamps())
	}

	sf := SealFact(300, 42)
	if sf.AvailableTs() != 300 || sf.Value() != 42 {
		t.Fatalf("SealFact mismatch: %d %d", sf.AvailableTs(), sf.Value())
	}
	sd := SealDerived(400, 99)
	if sd.Available().Micros() != 400 || sd.Value() != 99 {
		t.Fatalf("SealDerived mismatch: %d %d", sd.Available().Micros(), sd.Value())
	}

	t.Run("unsealed_value_panics", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("expected unsealed Causal.Value to panic")
			}
		}()
		var bad Causal[string]
		_ = bad.Value()
	})
	t.Run("unsealed_available_panics", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("expected unsealed Causal.Available to panic")
			}
		}()
		var bad Causal[string]
		_ = bad.Available()
	})
	t.Run("unsealed_available_ts_panics", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("expected unsealed Causal.AvailableTs to panic")
			}
		}()
		var bad Causal[string]
		_ = bad.AvailableTs()
	})
}

func TestFactKindsAll25AndPriorityAndTextRoundTrip(t *testing.T) {
	cases := []struct {
		kind     FactKind
		name     string
		priority int
	}{
		{FactUniverseStatus, "universe_status", 0},
		{FactCorpAction, "corp_action", 1},
		{FactFXRate, "fx_rate", 2},
		{FactMarkIndex, "mark_index", 3},
		{FactFundingRate, "funding_rate", 4},
		{FactBar, "bar", 5},
		{FactQuoteL1, "quote_l1", 6},
		{FactTradeTick, "trade_tick", 7},
		{FactBookL2Snapshot, "book_l2_snapshot", 8},
		{FactBookL2Delta, "book_l2_delta", 9},
		{FactSeries, "series", 10},
		{FactDisclosure, "disclosure", 11},
		{FactHorizonWatermark, "horizon_watermark", 12},
		{FactOrderDispatched, "order_dispatched", 13},
		{FactOrderBroadcastAccepted, "order_broadcast_accepted", 14},
		{FactCancelBroadcastAccepted, "cancel_broadcast_accepted", 15},
		{FactOrderAck, "order_ack", 16},
		{FactOrderReject, "order_reject", 17},
		{FactOrderFill, "order_fill", 18},
		{FactOrderCancel, "order_cancel", 19},
		{FactOrderCancelReject, "order_cancel_reject", 20},
		{FactOrderUnknown, "order_unknown", 21},
		{FactLiquidationOrADL, "liquidation_or_adl", 22},
		{FactExternalOrderSubmitted, "external_order_submitted", 23},
		{FactRiskControlEvent, "risk_control_event", 24},
	}

	if len(cases) != 25 {
		t.Fatalf("expected 25 FactKind cases, got %d", len(cases))
	}
	var all []FactKind
	for _, tc := range cases {
		if !tc.kind.Valid() {
			t.Fatalf("%s should be Valid()", tc.name)
		}
		if tc.kind.String() != tc.name {
			t.Fatalf("String() got %q want %q", tc.kind.String(), tc.name)
		}
		if got := FactKindPriority(tc.kind); got != tc.priority {
			t.Fatalf("FactKindPriority(%s) = %d, want %d", tc.name, got, tc.priority)
		}
		parsed, err := ParseFactKind(tc.name)
		if err != nil || parsed != tc.kind {
			t.Fatalf("ParseFactKind(%q) = (%v, %v), want %v", tc.name, parsed, err, tc.kind)
		}
		txt, err := tc.kind.MarshalText()
		if err != nil || string(txt) != tc.name {
			t.Fatalf("MarshalText(%s) = (%q, %v)", tc.name, txt, err)
		}
		var out FactKind
		if err := out.UnmarshalText(txt); err != nil || out != tc.kind {
			t.Fatalf("UnmarshalText(%q) = (%v, %v)", txt, out, err)
		}
		all = append(all, tc.kind)
	}

	raw, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []FactKind
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 25 {
		t.Fatalf("decoded len = %d, want 25", len(decoded))
	}
	for i := range all {
		if decoded[i] != all[i] {
			t.Fatalf("decoded[%d] = %v, want %v", i, decoded[i], all[i])
		}
	}

	for _, bad := range []FactKind{0, 26, 255} {
		if bad.Valid() || bad.String() != "" || FactKindPriority(bad) != 255 {
			t.Fatalf("invalid FactKind %d unexpectedly valid", bad)
		}
		if _, err := bad.MarshalText(); !errors.Is(err, ErrInvalidFactKind) {
			t.Fatalf("expected ErrInvalidFactKind for %d, got %v", bad, err)
		}
	}
	for _, badText := range []string{"", "BAR", "unknown", " bar"} {
		if _, err := ParseFactKind(badText); !errors.Is(err, ErrInvalidFactKind) {
			t.Fatalf("expected ErrInvalidFactKind for %q, got %v", badText, err)
		}
		var out FactKind
		if err := out.UnmarshalText([]byte(badText)); !errors.Is(err, ErrInvalidFactKind) {
			t.Fatalf("UnmarshalText(%q) got %v", badText, err)
		}
	}
}

func TestMetricUnitsAndValidateSeriesPayload(t *testing.T) {
	units := []struct {
		u    MetricUnit
		code uint8
		name string
	}{
		{UnitKRW, 1, "KRW"},
		{UnitUSD, 2, "USD"},
		{UnitSHARES, 3, "SHARES"},
		{UnitBPS, 4, "BPS"},
		{UnitRATIO, 5, "RATIO"},
		{UnitINDEX, 6, "INDEX"},
		{UnitCOUNT, 7, "COUNT"},
	}
	for _, tc := range units {
		if uint8(tc.u) != tc.code || !tc.u.Valid() || tc.u.String() != tc.name {
			t.Fatalf("unit mismatch: %+v", tc)
		}
		for _, text := range []string{tc.name, " " + tc.name + " "} {
			got, err := ParseMetricUnit(text)
			if err != nil || got != tc.u {
				t.Fatalf("ParseMetricUnit(%q) = (%v, %v)", text, got, err)
			}
		}
		txt, err := tc.u.MarshalText()
		if err != nil || string(txt) != tc.name {
			t.Fatalf("MarshalText(%s) = (%q, %v)", tc.name, txt, err)
		}
		var out MetricUnit
		if err := out.UnmarshalText(txt); err != nil || out != tc.u {
			t.Fatalf("UnmarshalText(%q) = (%v, %v)", txt, out, err)
		}
	}
	if got, err := ParseMetricUnit("krw"); err != nil || got != UnitKRW {
		t.Fatalf("ParseMetricUnit lowercase failed: %v, %v", got, err)
	}
	for _, bad := range []MetricUnit{0, 8} {
		if bad.Valid() || bad.String() != "" {
			t.Fatalf("invalid MetricUnit %d", bad)
		}
		if _, err := bad.MarshalText(); !errors.Is(err, ErrInvalidMetricUnit) {
			t.Fatalf("expected ErrInvalidMetricUnit, got %v", err)
		}
	}
	if _, err := ParseMetricUnit("EUR"); !errors.Is(err, ErrInvalidMetricUnit) {
		t.Fatalf("expected ErrInvalidMetricUnit for EUR, got %v", err)
	}

	valid := SeriesPayload{
		Date:        MakeDate(2025, time.January, 2),
		Series:      "VIX",
		Symbol:      "",
		Unit:        UnitINDEX,
		Value:       mustInt128(18),
		RevisionID:  "r1",
		AvailableTs: 1_700_000_000_000_000,
	}
	if err := ValidateSeriesPayload(valid); err != nil {
		t.Fatalf("valid SeriesPayload failed: %v", err)
	}
	invalidCases := []SeriesPayload{
		{Series: "VIX", Unit: UnitINDEX, AvailableTs: 1},
		{Date: valid.Date, Series: "", Unit: UnitINDEX, AvailableTs: 1},
		{Date: valid.Date, Series: " VIX", Unit: UnitINDEX, AvailableTs: 1},
		{Date: valid.Date, Series: "VIX", Symbol: " 005930", Unit: UnitINDEX, AvailableTs: 1},
		{Date: valid.Date, Series: "VIX", RevisionID: " r1", Unit: UnitINDEX, AvailableTs: 1},
		{Date: valid.Date, Series: "VIX", Unit: 0, AvailableTs: 1},
		{Date: valid.Date, Series: "VIX", Unit: UnitINDEX, AvailableTs: 0},
	}
	for i, inv := range invalidCases {
		if err := ValidateSeriesPayload(inv); !errors.Is(err, ErrInvalidSeriesPayload) {
			t.Fatalf("case %d: expected ErrInvalidSeriesPayload, got %v", i, err)
		}
	}
}

func TestConstructorsAccessorsAndDiscriminator(t *testing.T) {
	ts := Timestamps{SourceEvent: 1000, SourceAvailable: 2000, LocalReceived: 2100, IngestSeq: 7}
	barFlags := FactFlagBarVerifiedRaw | FactFlagBarSessionNXTPre
	barF := NewBarFact(ts, 1, BarPayload{
		Open: mustInt128(100), High: mustInt128(110), Low: mustInt128(95),
		Close: mustInt128(105), PrevClose: mustInt128(98), Volume: mustInt128(5000), Flags: barFlags,
	})
	barGot, ok := barF.Bar()
	if !ok || barGot.Open != mustInt128(100) || barGot.PrevClose != mustInt128(98) || barGot.Flags != barFlags {
		t.Fatalf("Bar() mismatch: %+v, %v", barGot, ok)
	}
	if barF.WithWarmup().Flags != (barFlags | FactFlagWarmup) {
		t.Fatalf("WithWarmup failed")
	}

	ttSeq := uint64(1)<<63 + 42
	ttF := NewTradeTickFact(ts, 2, TradeTickPayload{Price: mustInt128(50), Qty: mustInt128(3), AggressorSide: 1, Sequence: ttSeq})
	ttGot, ok := ttF.TradeTick()
	if !ok || ttGot.Sequence != ttSeq || ttGot.AggressorSide != 1 || ttGot.Price != mustInt128(50) {
		t.Fatalf("TradeTick() mismatch: %+v, %v", ttGot, ok)
	}
	if FactDiscriminator(ttF) == "" {
		t.Fatalf("expected non-empty TradeTick discriminator")
	}

	qF := NewQuoteL1Fact(ts, 2, QuoteL1Payload{BidPrice: mustInt128(99), BidQty: mustInt128(10), AskPrice: mustInt128(101), AskQty: mustInt128(20)})
	qGot, ok := qF.QuoteL1()
	if !ok || qGot.BidPrice != mustInt128(99) || qGot.AskQty != mustInt128(20) {
		t.Fatalf("QuoteL1() mismatch: %+v, %v", qGot, ok)
	}

	frF := NewFundingRateFact(ts, 3, fixed.Int128FromRaw(100), fixed.Int128FromRaw(200))
	if r, ov, ok := frF.FundingRate(); !ok || r != fixed.Int128FromRaw(100) || ov != fixed.Int128FromRaw(200) {
		t.Fatalf("FundingRate() mismatch: %v %v %v", r, ov, ok)
	}
	if _, ok := frF.ControlMeta(); ok {
		t.Fatalf("scalar FundingRate should not have ControlMeta")
	}

	sfrF := NewSettledFundingRateFact(ts, 3, fixed.Int128FromRaw(555), ControlMeta{VenueEventID: "ev-1", RealmKey: "live/BINANCE/main"})
	if sfrF.Flags != FactFlagFundingSettledOverride {
		t.Fatalf("expected FactFlagFundingSettledOverride")
	}
	if _, ov, ok := sfrF.FundingRate(); !ok || ov != fixed.Int128FromRaw(555) {
		t.Fatalf("SettledFundingRate override mismatch")
	}
	if cm, ok := sfrF.ControlMeta(); !ok || cm.VenueEventID != "ev-1" {
		t.Fatalf("SettledFundingRate ControlMeta mismatch")
	}

	miF := NewMarkIndexFact(ts, 3, MarkIndexPayload{Mark: mustInt128(10), Index: mustInt128(11), UnderlyingRefClose: mustInt128(12)})
	if mi, ok := miF.MarkIndex(); !ok || mi.UnderlyingRefClose != mustInt128(12) {
		t.Fatalf("MarkIndex() mismatch")
	}

	fxF := NewFXRateFact(ts, 4, mustInt128(1350))
	if fx, ok := fxF.FXRate(); !ok || fx != mustInt128(1350) {
		t.Fatalf("FXRate() mismatch")
	}

	usF := NewUniverseStatusFact(ts, 5, UniverseHalted)
	if st, ok := usF.UniverseStatus(); !ok || st != UniverseHalted {
		t.Fatalf("UniverseStatus() mismatch")
	}

	serF := NewSeriesFact(ts, 0, SeriesPayload{Date: MakeDate(2025, time.March, 1), Series: "CPI", Unit: UnitINDEX, Value: mustInt128(103), RevisionID: "r2", AvailableTs: 2000})
	if sm, ok := serF.SeriesMeta(); !ok || sm.Series != "CPI" || sm.RevisionID != "r2" {
		t.Fatalf("SeriesMeta() mismatch")
	}
	if FactDiscriminator(serF) == "" {
		t.Fatalf("expected Series discriminator")
	}

	discF := NewDisclosureFact(ts, 1, DisclosureMeta{RceptNo: "20250101000001", Supersedes: "20241231000001", SubKind: 1}, []byte(`{"ok":true}`))
	if dm, ok := discF.DisclosureMeta(); !ok || dm.RceptNo != "20250101000001" || dm.SubKind != 1 {
		t.Fatalf("DisclosureMeta() mismatch")
	}
	if dj, ok := discF.DisclosureJSON(); !ok || string(dj) != `{"ok":true}` {
		t.Fatalf("DisclosureJSON() mismatch")
	}
	if FactDiscriminator(discF) != "20250101000001" {
		t.Fatalf("Disclosure discriminator mismatch")
	}

	pns := mustInt128(50)
	caF := NewCorpActionFact(ts, 1, CorpActionPayload{
		Kind: CorpActionSpinoff, Num: 1, Den: 4, TaxBps: fixed.MustBps(1540),
		Override: &CorpActionAllocationOverride{ParentNewShares: &pns, CILCostBasis: mustInt128(12)},
	})
	if ca, ok := caF.CorpActionData(); !ok || ca.Kind != CorpActionSpinoff || ca.Override.CILCostBasis != mustInt128(12) {
		t.Fatalf("CorpActionData() mismatch")
	}
	if ov := caF.CorpActionOverride(); ov == nil || *ov.ParentNewShares != mustInt128(50) {
		t.Fatalf("CorpActionOverride() mismatch")
	}
	if FactDiscriminator(caF) != "105" {
		t.Fatalf("CorpAction discriminator mismatch: %q", FactDiscriminator(caF))
	}

	scaF := NewSettledCorpActionFact(ts, 1, CorpActionPayload{Kind: CorpActionCashDividend}, ControlMeta{VenueEventID: "ca-1"})
	if scaF.Flags != FactFlagCorpActionSettled {
		t.Fatalf("expected FactFlagCorpActionSettled")
	}
	if cm, ok := scaF.ControlMeta(); !ok || cm.VenueEventID != "ca-1" {
		t.Fatalf("SettledCorpAction ControlMeta mismatch")
	}

	hwF := NewHorizonWatermarkFact(ts, -12500, true)
	if hwF.Flags != FactFlagDecisionBarrier || hwF.InstrumentKey != 0 {
		t.Fatalf("HorizonWatermark flags/key mismatch")
	}
	if off, ok := hwF.ClockOffsetUs(); !ok || off != -12500 {
		t.Fatalf("ClockOffsetUs() mismatch: %d, %v", off, ok)
	}

	ctrlF := NewControlFact(ts, FactOrderDispatched, 1, ControlMeta{
		ControlSource: ControlSourceOperator, OrderAction: OrderActionCancel, CancelStage: CancelStageLatched,
		CancelSticky: true, LocateID: "LOC-1", RawJSON: []byte(`{"x":1}`),
	})
	if cm, ok := ctrlF.ControlMeta(); !ok || !cm.CancelSticky || cm.LocateID != "LOC-1" {
		t.Fatalf("ControlMeta() mismatch")
	}
	if cj, ok := ctrlF.ControlJSON(); !ok || string(cj) != `{"x":1}` {
		t.Fatalf("ControlJSON() mismatch")
	}
	if FactDiscriminator(barF) != "" || FactDiscriminator(hwF) != "" {
		t.Fatalf("expected empty discriminator for Bar/HorizonWatermark")
	}
}

func TestNewStreamRejectsAcausalAndZeroTimestamps(t *testing.T) {
	if _, err := NewStream([]Fact{{TS: Timestamps{SourceEvent: 0, SourceAvailable: 10}}}); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on zero event ts, got %v", err)
	}
	if _, err := NewStream([]Fact{{TS: Timestamps{SourceEvent: -5, SourceAvailable: 10}}}); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on negative event ts, got %v", err)
	}
	if _, err := NewStream([]Fact{{TS: Timestamps{SourceEvent: 10, SourceAvailable: 0}}}); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on zero available ts, got %v", err)
	}
	if _, err := NewStream([]Fact{{TS: Timestamps{SourceEvent: 200, SourceAvailable: 199}}}); !errors.Is(err, ErrAcausalTimestamp) {
		t.Fatalf("expected ErrAcausalTimestamp when Available < Event, got %v", err)
	}

	s, err := NewStream([]Fact{
		NewBarFact(Timestamps{SourceEvent: 20, SourceAvailable: 30, IngestSeq: 2}, 2, BarPayload{}),
		NewBarFact(Timestamps{SourceEvent: 10, SourceAvailable: 10, IngestSeq: 5}, 1, BarPayload{}),
		NewUniverseStatusFact(Timestamps{SourceEvent: 20, SourceAvailable: 30, IngestSeq: 9}, 3, UniverseListed),
		NewBarFact(Timestamps{SourceEvent: 15, SourceAvailable: 30, IngestSeq: 1}, 4, BarPayload{}),
	})
	if err != nil {
		t.Fatalf("NewStream valid failed: %v", err)
	}
	if s.Len() != 4 {
		t.Fatalf("expected len 4, got %d", s.Len())
	}
	first, ok := s.FirstAvailable()
	if !ok || first.Micros() != 10 {
		t.Fatalf("FirstAvailable got %d, %v", first.Micros(), ok)
	}
	last, ok := s.LastAvailable()
	if !ok || last.Micros() != 30 {
		t.Fatalf("LastAvailable got %d, %v", last.Micros(), ok)
	}
	sl := s.CausalSlice(NewDecisionTime(30))
	wantKeys := []uint32{1, 3, 4, 2}
	for i, w := range wantKeys {
		if sl[i].Value().InstrumentKey != w {
			t.Fatalf("order[%d] got key %d want %d", i, sl[i].Value().InstrumentKey, w)
		}
	}

	before := s.FilterBefore(NewDecisionTime(30))
	if before.Len() != 1 {
		t.Fatalf("FilterBefore expected 1 fact, got %d", before.Len())
	}
	from := s.FilterFrom(NewDecisionTime(30))
	if from.Len() != 3 {
		t.Fatalf("FilterFrom expected 3 facts, got %d", from.Len())
	}
}

func TestStreamCursorZeroAllocAndCausalBarrier(t *testing.T) {
	const totalFacts = 50_000
	const factsPerStep = 50
	facts := make([]Fact, 0, totalFacts)
	for i := 0; i < totalFacts; i++ {
		step := int64((i/factsPerStep + 1) * 1_000)
		facts = append(facts, NewBarFact(Timestamps{
			SourceEvent:     step - 100,
			SourceAvailable: step,
			IngestSeq:       uint64(i + 1),
		}, 1, BarPayload{Close: fixed.Int128FromRaw(int64(i))}))
	}
	s, err := NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	times := s.DecisionTimes()
	if len(times) != totalFacts/factsPerStep {
		t.Fatalf("expected %d decision times, got %d", totalFacts/factsPerStep, len(times))
	}

	cur := s.Cursor()
	if _, ok := cur.NextAt(NewDecisionTime(999)); ok {
		t.Fatalf("cursor leaked future fact at t=999")
	}

	seen := 0
	for stepIdx, dt := range times {
		count := 0
		for {
			cf, ok := cur.NextAt(dt)
			if !ok {
				break
			}
			if cf.Available().Micros() != dt.Micros() {
				t.Fatalf("step %d available mismatch: %d vs %d", stepIdx, cf.Available().Micros(), dt.Micros())
			}
			if cf.Value().TS.IngestSeq != uint64(seen+1) {
				t.Fatalf("seq mismatch: got %d want %d", cf.Value().TS.IngestSeq, seen+1)
			}
			seen++
			count++
		}
		if count != factsPerStep {
			t.Fatalf("step %d count got %d want %d", stepIdx, count, factsPerStep)
		}
	}
	if seen != totalFacts {
		t.Fatalf("total seen %d != %d", seen, totalFacts)
	}

	allocs := testing.AllocsPerRun(20, func() {
		c := s.Cursor()
		n := 0
		for _, dt := range times {
			for {
				cf, ok := c.NextAt(dt)
				if !ok {
					break
				}
				if cf.Value().TS.IngestSeq == 0 {
					t.Fatal("zero seq")
				}
				n++
			}
		}
		if n != totalFacts {
			t.Fatal("count mismatch")
		}
	})
	if allocs != 0 {
		t.Fatalf("expected 0 heap allocations in StreamCursor traversal, got %v", allocs)
	}
}

func TestDateAndJSONRoundTrip(t *testing.T) {
	d := MakeDate(2024, time.December, 30)
	if d.IsZero() || d.Year() != 2024 || d.Month() != time.December || d.Day() != 30 {
		t.Fatalf("Date field mismatch")
	}
	if d.Compact() != "20241230" || d.Int() != 20241230 || d.ISO() != "2024-12-30" {
		t.Fatalf("Date format mismatch")
	}
	if d.Weekday() != time.Monday || d.DaysSince(MakeDate(2024, time.December, 25)) != 5 {
		t.Fatalf("Date arithmetic mismatch")
	}
	if !d.After(MakeDate(2024, time.December, 29)) || d.Compare(MakeDate(2024, time.December, 29)) <= 0 {
		t.Fatalf("Date comparison mismatch")
	}

	in := struct {
		D  Date         `json:"d"`
		DZ Date         `json:"dz"`
		E  EventTs      `json:"e"`
		A  AvailableTs  `json:"a"`
		R  ReceivedTs   `json:"r"`
		DT DecisionTime `json:"dt"`
	}{
		D: d, E: NewEventTs(1001), A: NewAvailableTs(1002), R: NewReceivedTs(1003), DT: NewDecisionTime(1004),
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"d":"2024-12-30","dz":"","e":1001,"a":1002,"r":1003,"dt":1004}`
	if string(raw) != want {
		t.Fatalf("marshal got %s want %s", string(raw), want)
	}
	var out = in
	out.D = Date{}
	out.E = EventTs{}
	out.A = AvailableTs{}
	out.R = ReceivedTs{}
	out.DT = DecisionTime{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out != in {
		t.Fatalf("round-trip mismatch: got %+v want %+v", out, in)
	}
}

func TestKSTDayStartAndDateFromKSTMicros(t *testing.T) {
	holdoutStart := MakeDate(2025, time.January, 1)
	dayStart := holdoutStart.KSTDayStartMicros()
	mktOpen := holdoutStart.KSTMarketOpenMicros()
	if mktOpen-dayStart != 9*3600*1_000_000 {
		t.Fatalf("expected 9h offset between KSTDayStart and KSTMarketOpen, got %d", mktOpen-dayStart)
	}
	preMarketUTC := time.Date(2024, time.December, 31, 22, 30, 0, 0, time.UTC)
	preMarketUs := UtcMicros(preMarketUTC.UnixMicro())
	if preMarketUs < dayStart || preMarketUs >= mktOpen {
		t.Fatalf("07:30 KST must be in [KSTDayStart, KSTMarketOpen): %d vs [%d, %d)", preMarketUs, dayStart, mktOpen)
	}
	if gotDate := DateFromKSTMicros(preMarketUs); gotDate != holdoutStart {
		t.Fatalf("DateFromKSTMicros(2025-01-01 07:30 KST) got %s want %s", gotDate.ISO(), holdoutStart.ISO())
	}
	prevEveUTC := time.Date(2024, time.December, 31, 14, 59, 59, 999999, time.UTC)
	if got := DateFromKSTMicros(UtcMicros(prevEveUTC.UnixMicro())); got.ISO() != "2024-12-31" {
		t.Fatalf("23:59:59.999999 KST got %s want 2024-12-31", got.ISO())
	}
	if holdoutStart.USMarketOpenMicros() >= holdoutStart.USMarketCloseMicros() {
		t.Fatalf("expected USMarketOpenMicros < USMarketCloseMicros")
	}
}

func TestUSDSTMarketSessionMicros(t *testing.T) {
	sessionCases := []struct {
		iso       string
		openHour  int
		closeHour int
	}{
		{"2026-01-15", 14, 21},
		{"2026-03-07", 14, 21},
		{"2026-03-08", 13, 20},
		{"2026-07-15", 13, 20},
		{"2026-10-31", 13, 20},
		{"2026-11-01", 14, 21},
		{"2000-04-01", 14, 21},
		{"2000-04-02", 13, 20},
		{"2000-10-28", 13, 20},
		{"2000-10-29", 14, 21},
		{"1980-04-26", 14, 21},
		{"1980-04-27", 13, 20},
		{"1980-10-25", 13, 20},
		{"1980-10-26", 14, 21},
	}
	for _, tc := range sessionCases {
		d, err := ParseDate(tc.iso)
		if err != nil {
			t.Fatal(err)
		}
		wantOpen := UtcMicros(time.Date(d.Year(), d.Month(), d.Day(), tc.openHour, 30, 0, 0, time.UTC).UnixMicro())
		wantClose := UtcMicros(time.Date(d.Year(), d.Month(), d.Day(), tc.closeHour, 0, 0, 0, time.UTC).UnixMicro())
		if d.USMarketOpenMicros() != wantOpen || d.USMarketCloseMicros() != wantClose {
			t.Fatalf("%s US session got [%d, %d], want [%d, %d]", tc.iso, d.USMarketOpenMicros(), d.USMarketCloseMicros(), wantOpen, wantClose)
		}
	}

	nyCases := []struct {
		utc     time.Time
		wantISO string
	}{
		{time.Date(2025, time.January, 1, 4, 59, 59, 999999000, time.UTC), "2024-12-31"},
		{time.Date(2025, time.January, 1, 5, 0, 0, 0, time.UTC), "2025-01-01"},
		{time.Date(2026, time.March, 8, 4, 59, 59, 999999000, time.UTC), "2026-03-07"},
		{time.Date(2026, time.March, 8, 5, 0, 0, 0, time.UTC), "2026-03-08"},
		{time.Date(2026, time.March, 8, 6, 59, 59, 999999000, time.UTC), "2026-03-08"},
		{time.Date(2026, time.March, 8, 7, 0, 0, 0, time.UTC), "2026-03-08"},
		{time.Date(2026, time.March, 9, 3, 59, 59, 999999000, time.UTC), "2026-03-08"},
		{time.Date(2026, time.March, 9, 4, 0, 0, 0, time.UTC), "2026-03-09"},
		{time.Date(2026, time.November, 1, 3, 59, 59, 999999000, time.UTC), "2026-10-31"},
		{time.Date(2026, time.November, 1, 4, 0, 0, 0, time.UTC), "2026-11-01"},
		{time.Date(2026, time.November, 1, 5, 59, 59, 999999000, time.UTC), "2026-11-01"},
		{time.Date(2026, time.November, 1, 6, 0, 0, 0, time.UTC), "2026-11-01"},
		{time.Date(2026, time.November, 2, 4, 59, 59, 999999000, time.UTC), "2026-11-01"},
		{time.Date(2026, time.November, 2, 5, 0, 0, 0, time.UTC), "2026-11-02"},
	}
	for _, tc := range nyCases {
		got := DateFromNYMicros(UtcMicros(tc.utc.UnixMicro()))
		if got.ISO() != tc.wantISO {
			t.Fatalf("DateFromNYMicros(%s) = %s, want %s", tc.utc.Format(time.RFC3339Nano), got.ISO(), tc.wantISO)
		}
	}
}
