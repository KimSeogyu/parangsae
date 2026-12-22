package timeline

import (
	"encoding/json"
	"errors"
	"testing"
)

type testMutableCloner struct {
	price int64
}

func (c *testMutableCloner) Clone() any {
	if c == nil {
		return (*testMutableCloner)(nil)
	}
	cp := *c
	return &cp
}

func TestHardening_CausalAndMutateFutureNoPayloadAliasing(t *testing.T) {
	pastMap := map[string]int64{"px": 10_000}
	futMap := map[string]int64{"px": 99_999}
	pastSlice := []int64{10_000}
	futPtr := &testMutableCloner{price: 99_999}

	s, err := NewStream([]Fact{
		{TS: Timestamps{Event: NewEventTs(100), Available: NewAvailableTs(100)}, Seq: 1, Symbol: "A", Kind: FactBar, Payload: pastMap},
		{TS: Timestamps{Event: NewEventTs(100), Available: NewAvailableTs(100)}, Seq: 2, Symbol: "B", Kind: FactBar, Payload: pastSlice},
		{TS: Timestamps{Event: NewEventTs(200), Available: NewAvailableTs(200)}, Seq: 3, Symbol: "A", Kind: FactBar, Payload: futMap},
		{TS: Timestamps{Event: NewEventTs(200), Available: NewAvailableTs(200)}, Seq: 4, Symbol: "C", Kind: FactBar, Payload: futPtr},
	})
	if err != nil {
		t.Fatal(err)
	}

	pastMap["px"] = 777
	pastSlice[0] = 777
	futPtr.price = 777

	sl := s.CausalSlice(NewDecisionTime(100))
	if got := sl[0].Value().Payload.(map[string]int64)["px"]; got != 10_000 {
		t.Fatalf("NewStream aliased caller map: got %d want 10000", got)
	}
	sl[0].Value().Payload.(map[string]int64)["px"] = 1
	sl[1].Value().Payload.([]int64)[0] = 2

	if got := s.CausalSlice(NewDecisionTime(100))[0].Value().Payload.(map[string]int64)["px"]; got != 10_000 {
		t.Fatalf("CausalSlice.Value() aliased Stream map: got %d want 10000", got)
	}
	if got := s.CausalSlice(NewDecisionTime(100))[1].Value().Payload.([]int64)[0]; got != 10_000 {
		t.Fatalf("CausalSlice.Value() aliased Stream slice: got %d want 10000", got)
	}

	mut, err := s.MutateFuture(func(f Fact) Fact {
		if m, ok := f.Payload.(map[string]int64); ok {
			m["px"] = -1
		}
		if c, ok := f.Payload.(*testMutableCloner); ok {
			c.price = -1
		}
		return f
	}).After(NewDecisionTime(100))
	if err != nil {
		t.Fatal(err)
	}
	origAll := s.CausalSlice(NewDecisionTime(200))
	mutAll := mut.CausalSlice(NewDecisionTime(200))
	if got := origAll[2].Value().Payload.(map[string]int64)["px"]; got != 99_999 {
		t.Fatalf("MutateFuture aliased original future map: got %d want 99999", got)
	}
	if got := origAll[3].Value().Payload.(*testMutableCloner).price; got != 99_999 {
		t.Fatalf("MutateFuture aliased original future cloner: got %d want 99999", got)
	}
	if got := mutAll[2].Value().Payload.(map[string]int64)["px"]; got != -1 {
		t.Fatalf("expected mutated map to be -1, got %d", got)
	}
	if got := mutAll[3].Value().Payload.(*testMutableCloner).price; got != -1 {
		t.Fatalf("expected mutated cloner to be -1, got %d", got)
	}
}

func TestHardening_NewStreamDeterministicTieOrderAndJSONValidation(t *testing.T) {
	ts := Timestamps{Event: NewEventTs(100), Available: NewAvailableTs(100)}
	fA := Fact{TS: ts, Seq: 1, Symbol: "A", Kind: FactBar, Payload: int64(1)}
	fB := Fact{TS: ts, Seq: 1, Symbol: "B", Kind: FactBar, Payload: int64(2)}
	s1, err := NewStream([]Fact{fA, fB})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := NewStream([]Fact{fB, fA})
	if err != nil {
		t.Fatal(err)
	}
	c1 := s1.CausalSlice(NewDecisionTime(100))
	c2 := s2.CausalSlice(NewDecisionTime(100))
	if c1[0].Value().Symbol != c2[0].Value().Symbol || c1[1].Value().Symbol != c2[1].Value().Symbol {
		t.Fatalf("NewStream tie order depends on input order: %s,%s vs %s,%s",
			c1[0].Value().Symbol, c1[1].Value().Symbol, c2[0].Value().Symbol, c2[1].Value().Symbol)
	}

	var ev EventTs
	if err := json.Unmarshal([]byte(`0`), &ev); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on EventTs=0, got %v", err)
	}
	if err := json.Unmarshal([]byte(`-10`), &ev); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on EventTs=-10, got %v", err)
	}
	var av AvailableTs
	if err := json.Unmarshal([]byte(`0`), &av); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on AvailableTs=0, got %v", err)
	}
	if err := json.Unmarshal([]byte(`-12345`), &av); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on AvailableTs=-12345, got %v", err)
	}
	var rv ReceivedTs
	if err := json.Unmarshal([]byte(`-1`), &rv); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on ReceivedTs=-1, got %v", err)
	}
	var dt DecisionTime
	if err := json.Unmarshal([]byte(`-1`), &dt); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("expected ErrInvalidTimestamp on DecisionTime=-1, got %v", err)
	}
}
