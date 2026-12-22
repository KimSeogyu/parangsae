package timeline

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestCausalGateBlocksFutureAndPanicsOnZeroValue(t *testing.T) {
	obs := NewObservation(Timestamps{
		Event:     NewEventTs(100),
		Available: NewAvailableTs(200),
		Received:  NewReceivedTs(210),
	}, "DART-001")

	if _, ok := obs.CausalAt(NewDecisionTime(199)); ok {
		t.Fatalf("expected future observation to be blocked")
	}
	c, ok := obs.CausalAt(NewDecisionTime(200))
	if !ok || c.Value() != "DART-001" || c.Available().Micros() != 200 {
		t.Fatalf("expected observation at exact boundary to pass")
	}
	if obs.Timestamps().Event.Micros() != 100 {
		t.Fatalf("unexpected timestamps: %+v", obs.Timestamps())
	}

	defer func() {
		if r := recover(); r == nil {
			t.Fatalf("expected unsealed Causal zero value to panic")
		}
	}()
	var bad Causal[string]
	_ = bad.Value()
}

func TestNewStreamRejectsAcausalAndZeroTimestamps(t *testing.T) {
	if _, err := NewStream([]Fact{{
		TS: Timestamps{Event: NewEventTs(0), Available: NewAvailableTs(10)},
	}}); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on zero event ts, got %v", err)
	}
	if _, err := NewStream([]Fact{{
		TS: Timestamps{Event: NewEventTs(-5), Available: NewAvailableTs(10)},
	}}); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on negative event ts, got %v", err)
	}
	if _, err := NewStream([]Fact{{
		TS: Timestamps{Event: NewEventTs(10), Available: NewAvailableTs(0)},
	}}); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on zero available ts, got %v", err)
	}
	if _, err := NewStream([]Fact{{
		TS: Timestamps{Event: NewEventTs(200), Available: NewAvailableTs(199)},
	}}); !errors.Is(err, ErrAcausalTimestamp) {
		t.Fatalf("expected ErrAcausalTimestamp when Available < Event, got %v", err)
	}

	s, err := NewStream([]Fact{
		{TS: Timestamps{Event: NewEventTs(20), Available: NewAvailableTs(30)}, Seq: 2, Symbol: "B"},
		{TS: Timestamps{Event: NewEventTs(10), Available: NewAvailableTs(10)}, Seq: 5, Symbol: "A"},
		{TS: Timestamps{Event: NewEventTs(15), Available: NewAvailableTs(30)}, Seq: 9, Symbol: "C"},
		{TS: Timestamps{Event: NewEventTs(20), Available: NewAvailableTs(30)}, Seq: 1, Symbol: "D"},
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
	wantSyms := []string{"A", "C", "D", "B"}
	for i, w := range wantSyms {
		if sl[i].Value().Symbol != w {
			t.Fatalf("order[%d] got %s want %s", i, sl[i].Value().Symbol, w)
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
		step := UtcMicros((i/factsPerStep + 1) * 1_000)
		facts = append(facts, Fact{
			TS: Timestamps{
				Event:     NewEventTs(step - 100),
				Available: NewAvailableTs(step),
			},
			Seq:     uint64(i + 1),
			Symbol:  "005930",
			Kind:    FactBar,
			Payload: int64(i),
		})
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
			if cf.Value().Seq != uint64(seen+1) {
				t.Fatalf("seq mismatch: got %d want %d", cf.Value().Seq, seen+1)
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
				if cf.Value().Seq == 0 {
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

func TestMutateFutureSkipsSortAndBlocksPrefixInjection(t *testing.T) {
	s, err := NewStream([]Fact{
		{TS: Timestamps{Event: NewEventTs(10), Available: NewAvailableTs(10)}, Seq: 1, Symbol: "005930", Kind: FactBar, Payload: int64(70000)},
		{TS: Timestamps{Event: NewEventTs(20), Available: NewAvailableTs(20)}, Seq: 2, Symbol: "005930", Kind: FactDisclosure, Payload: "INIT"},
		{TS: Timestamps{Event: NewEventTs(30), Available: NewAvailableTs(30)}, Seq: 3, Symbol: "005930", Kind: FactDisclosure, Payload: "AMEND1"},
		{TS: Timestamps{Event: NewEventTs(40), Available: NewAvailableTs(40)}, Seq: 4, Symbol: "005930", Kind: FactDisclosure, Payload: "AMEND2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cutoff := NewDecisionTime(20)
	mut, err := s.MutateFuture(func(f Fact) Fact {
		f.Payload = "CORRUPTED"
		return f
	}).After(cutoff)
	if err != nil {
		t.Fatalf("MutateFuture valid failed: %v", err)
	}
	origSlice := s.CausalSlice(cutoff)
	mutSlice := mut.CausalSlice(cutoff)
	if len(origSlice) != 2 || len(mutSlice) != 2 {
		t.Fatalf("prefix length mismatch: %d vs %d", len(origSlice), len(mutSlice))
	}
	for i := range origSlice {
		if origSlice[i].Value() != mutSlice[i].Value() {
			t.Fatalf("prefix item %d mutated", i)
		}
	}

	reordered, err := s.MutateFuture(func(f Fact) Fact {
		if f.Seq == 3 {
			f.TS.Available = NewAvailableTs(50)
		}
		return f
	}).After(cutoff)
	if err != nil {
		t.Fatalf("MutateFuture reorder failed: %v", err)
	}
	all := reordered.CausalSlice(NewDecisionTime(60))
	if len(all) != 4 || all[2].Value().Seq != 4 || all[3].Value().Seq != 3 {
		t.Fatalf("expected tail re-sort when order changed, got seqs %d, %d", all[2].Value().Seq, all[3].Value().Seq)
	}

	if _, err := s.MutateFuture(func(f Fact) Fact {
		f.TS.Available = NewAvailableTs(20)
		f.TS.Event = NewEventTs(15)
		return f
	}).After(cutoff); !errors.Is(err, ErrInvalidMutation) {
		t.Fatalf("expected ErrInvalidMutation when mutating Available <= cutoff, got %v", err)
	}

	if _, err := s.MutateFuture(func(f Fact) Fact {
		f.TS.Event = NewEventTs(100)
		f.TS.Available = NewAvailableTs(50)
		return f
	}).After(cutoff); !errors.Is(err, ErrAcausalTimestamp) {
		t.Fatalf("expected ErrAcausalTimestamp on acausal mutated fact, got %v", err)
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
	gotDate := DateFromKSTMicros(preMarketUs)
	if gotDate != holdoutStart {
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

func TestJSONRoundTripDateAndTimestamps(t *testing.T) {
	in := struct {
		D  Date         `json:"d"`
		DZ Date         `json:"dz"`
		E  EventTs      `json:"e"`
		A  AvailableTs  `json:"a"`
		R  ReceivedTs   `json:"r"`
		DT DecisionTime `json:"dt"`
	}{
		D:  MakeDate(2024, time.December, 30),
		E:  NewEventTs(1001),
		A:  NewAvailableTs(1002),
		R:  NewReceivedTs(1003),
		DT: NewDecisionTime(1004),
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
