package timeline

import (
	"testing"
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
	if !ok || c.Value() != "DART-001" {
		t.Fatalf("expected observation at exact boundary to pass")
	}

	defer func() {
		if r := recover(); r == nil {
			t.Fatalf("expected unsealed Causal zero value to panic")
		}
	}()
	var bad Causal[string]
	_ = bad.Value()
}

func TestStreamFutureMutationPreservesPrefix(t *testing.T) {
	s := NewStream([]Fact{
		{TS: Timestamps{Event: NewEventTs(10), Available: NewAvailableTs(10)}, Seq: 1, Symbol: "005930", Kind: FactBar, Payload: int64(70000)},
		{TS: Timestamps{Event: NewEventTs(20), Available: NewAvailableTs(20)}, Seq: 2, Symbol: "005930", Kind: FactDisclosure, Payload: "INIT"},
		{TS: Timestamps{Event: NewEventTs(30), Available: NewAvailableTs(30)}, Seq: 3, Symbol: "005930", Kind: FactDisclosure, Payload: "AMEND"},
	})
	cutoff := NewDecisionTime(20)
	mut := s.MutateAfter(cutoff, func(f Fact) Fact {
		f.Payload = "CORRUPTED"
		return f
	})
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
}
