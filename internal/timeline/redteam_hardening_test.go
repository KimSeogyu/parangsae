package timeline

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func TestHardening_SparseFactNoAliasingOnInputOrAccessors(t *testing.T) {
	bids := []BookLevel{{Price: fixed.Int128FromRaw(100), Qty: fixed.Int128FromRaw(5)}}
	asks := []BookLevel{{Price: fixed.Int128FromRaw(102), Qty: fixed.Int128FromRaw(7)}}
	rawDisc := []byte(`{"amt":100}`)
	rawCtrl := []byte(`{"msg":"ok"}`)
	pns := fixed.Int128FromRaw(42)
	ca := CorpActionPayload{
		Kind:     CorpActionSpinoff,
		Override: &CorpActionAllocationOverride{ParentNewShares: &pns, CILCostBasis: fixed.Int128FromRaw(9)},
	}

	s, err := NewStream([]Fact{
		NewBookL2SnapshotFact(Timestamps{SourceEvent: 100, SourceAvailable: 100, IngestSeq: 1}, 1, 10, BookL2Payload{Bids: bids, Asks: asks}),
		NewDisclosureFact(Timestamps{SourceEvent: 100, SourceAvailable: 100, IngestSeq: 2}, 1, DisclosureMeta{RceptNo: "R1", SubKind: 1}, rawDisc),
		NewCorpActionFact(Timestamps{SourceEvent: 200, SourceAvailable: 200, IngestSeq: 3}, 1, ca),
		NewControlFact(Timestamps{SourceEvent: 200, SourceAvailable: 200, IngestSeq: 4}, FactRiskControlEvent, 1, ControlMeta{ReasonCode: "bootstrap", RawJSON: rawCtrl}),
	})
	if err != nil {
		t.Fatal(err)
	}

	bids[0].Price = fixed.Int128FromRaw(999)
	asks[0].Price = fixed.Int128FromRaw(999)
	rawDisc[2] = 'X'
	rawCtrl[2] = 'X'
	pns = fixed.Int128FromRaw(999)
	ca.Override.CILCostBasis = fixed.Int128FromRaw(999)

	sl := s.CausalSlice(NewDecisionTime(200))
	if got := sl[0].Value().BidAt(0).Price; got != fixed.Int128FromRaw(100) {
		t.Fatalf("NewBookL2SnapshotFact aliased caller bids: %v", got)
	}
	if dj, _ := sl[1].Value().DisclosureJSON(); string(dj) != `{"amt":100}` {
		t.Fatalf("NewDisclosureFact aliased caller rawJSON: %s", dj)
	} else {
		dj[2] = 'Z'
	}
	if dj2, _ := sl[1].Value().DisclosureJSON(); string(dj2) != `{"amt":100}` {
		t.Fatalf("DisclosureJSON() aliased internal bytes: %s", dj2)
	}
	if ov := sl[2].Value().CorpActionOverride(); *ov.ParentNewShares != fixed.Int128FromRaw(42) || ov.CILCostBasis != fixed.Int128FromRaw(9) {
		t.Fatalf("NewCorpActionFact aliased caller override")
	} else {
		*ov.ParentNewShares = fixed.Int128FromRaw(888)
	}
	if ov2 := sl[2].Value().CorpActionOverride(); *ov2.ParentNewShares != fixed.Int128FromRaw(42) {
		t.Fatalf("CorpActionOverride() aliased ParentNewShares")
	}
	if cj, _ := sl[3].Value().ControlJSON(); string(cj) != `{"msg":"ok"}` {
		t.Fatalf("NewControlFact aliased caller RawJSON: %s", cj)
	} else {
		cj[2] = 'Z'
	}
	if cj2, _ := sl[3].Value().ControlJSON(); string(cj2) != `{"msg":"ok"}` {
		t.Fatalf("ControlJSON() aliased internal RawJSON: %s", cj2)
	}
}

func TestHardening_NewStreamDeterministicTieOrderAndJSONValidation(t *testing.T) {
	ts := Timestamps{SourceEvent: 100, SourceAvailable: 100, IngestSeq: 1}
	fA := NewBarFact(ts, 1, BarPayload{Close: fixed.Int128FromRaw(1)})
	fB := NewBarFact(ts, 2, BarPayload{Close: fixed.Int128FromRaw(2)})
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
	if c1[0].Value().InstrumentKey != c2[0].Value().InstrumentKey || c1[1].Value().InstrumentKey != c2[1].Value().InstrumentKey {
		t.Fatalf("NewStream tie order depends on input order: %d,%d vs %d,%d",
			c1[0].Value().InstrumentKey, c1[1].Value().InstrumentKey, c2[0].Value().InstrumentKey, c2[1].Value().InstrumentKey)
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
