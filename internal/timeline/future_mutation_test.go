package timeline

import (
	"errors"
	"math/rand/v2"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

func mutationTestFacts(rng *rand.Rand, n int) []Fact {
	facts := make([]Fact, n)
	for i := range facts {
		us := int64(100 + 10*rng.IntN(n/3+1))
		facts[i] = NewBarFact(
			Timestamps{
				SourceEvent:     us,
				SourceAvailable: us + int64(rng.IntN(3)),
				IngestSeq:       uint64(i + 1),
			},
			uint32(1+rng.IntN(4)),
			BarPayload{Close: fixed.Int128FromRaw(int64(i))},
		)
	}
	return facts
}

func delayAndNegate(f Fact) Fact {
	neg, _ := f.Slots[3].Neg()
	f.Slots[3] = neg
	f.TS.SourceAvailable += int64(f.TS.IngestSeq % 5)
	return f
}

func streamFacts(s *Stream) []Fact {
	last, ok := s.LastAvailable()
	if !ok {
		return nil
	}
	var out []Fact
	cur := s.Cursor()
	for {
		cf, more := cur.NextAt(NewDecisionTime(last.Micros()))
		if !more {
			return out
		}
		out = append(out, cf.Value())
	}
}

func mutatedAfterOracle(t *testing.T, s *Stream, cutoff DecisionTime, mutate func(Fact) Fact) []Fact {
	t.Helper()
	facts := streamFacts(s)
	for i, f := range facts {
		if f.TS.SourceAvailable > int64(cutoff.Micros()) {
			facts[i] = mutate(f)
		}
	}
	want, err := NewStream(facts)
	if err != nil {
		t.Fatal(err)
	}
	return streamFacts(want)
}

func TestHorizonWatermarkMonotonic(t *testing.T) {
	var hw HorizonWatermark
	if hw.Current() != 0 {
		t.Fatalf("expected 0 initial watermark")
	}
	if got := hw.Advance(500); got != 500 || hw.Current() != 500 {
		t.Fatalf("Advance(500) = %d", got)
	}
	if got := hw.Advance(300); got != 500 || hw.Current() != 500 {
		t.Fatalf("Advance(300) regressed to %d", got)
	}
	if got := AdvanceHorizonWatermark(500, 400); got != 500 {
		t.Fatalf("AdvanceHorizonWatermark regressed to %d", got)
	}
	if got := AdvanceHorizonWatermark(500, 900); got != 900 {
		t.Fatalf("AdvanceHorizonWatermark(500, 900) = %d", got)
	}
}

func TestMutateFutureEqualsMutatingEveryFactAfterEachCutoff(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	for round := range 40 {
		s, err := NewStream(mutationTestFacts(rng, 6+rng.IntN(40)))
		if err != nil {
			t.Fatal(err)
		}
		original := streamFacts(s)
		mutation := s.MutateFuture(delayAndNegate)
		for _, cutoff := range append([]DecisionTime{NewDecisionTime(1)}, s.DecisionTimes()...) {
			got, err := mutation.After(cutoff)
			if err != nil {
				t.Fatal(err)
			}
			want := mutatedAfterOracle(t, s, cutoff, delayAndNegate)
			facts := streamFacts(got)
			if got.Len() != len(want) || len(facts) != len(want) {
				t.Fatalf("round %d cutoff %d: %d facts, want %d", round, cutoff.Micros(), len(facts), len(want))
			}
			for i := range want {
				if facts[i] != want[i] {
					t.Fatalf("round %d cutoff %d fact %d: %+v, want %+v", round, cutoff.Micros(), i, facts[i], want[i])
				}
			}
			assertStreamViewsAgree(t, got)
		}
		for i, f := range streamFacts(s) {
			if f != original[i] {
				t.Fatalf("round %d: mutating the future changed fact %d of the source stream", round, i)
			}
		}
	}
}

func assertStreamViewsAgree(t *testing.T, s *Stream) {
	t.Helper()
	facts := streamFacts(s)
	for _, dt := range s.DecisionTimes() {
		visible := s.CausalSlice(dt)
		before, from := streamFacts(s.FilterBefore(dt)), streamFacts(s.FilterFrom(dt))
		if len(before)+len(from) != len(facts) {
			t.Fatalf("window split at %d loses facts: %d + %d != %d", dt.Micros(), len(before), len(from), len(facts))
		}
		for i, f := range append(before, from...) {
			if f != facts[i] {
				t.Fatalf("window split at %d changed fact %d", dt.Micros(), i)
			}
		}
		for i, cf := range visible {
			if cf.Value() != facts[i] || cf.Available().Micros() > dt.Micros() {
				t.Fatalf("causal slice at %d exposes a wrong fact %d", dt.Micros(), i)
			}
		}
		if n := len(visible); n < len(facts) && facts[n].TS.SourceAvailable <= int64(dt.Micros()) {
			t.Fatalf("causal slice at %d hides visible fact %d", dt.Micros(), n)
		}
	}
}

func TestMutateFutureMutatesEachFactOnceForAllCutoffs(t *testing.T) {
	s, err := NewStream(mutationTestFacts(rand.New(rand.NewPCG(3, 5)), 60))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	mutation := s.MutateFuture(func(f Fact) Fact {
		calls++
		return delayAndNegate(f)
	})
	for _, cutoff := range s.DecisionTimes() {
		if _, err := mutation.After(cutoff); err != nil {
			t.Fatal(err)
		}
	}
	if calls != s.Len() {
		t.Fatalf("mutated %d facts for %d cutoffs over %d facts, want one mutation per fact", calls, len(s.DecisionTimes()), s.Len())
	}
}

func TestMutateFutureOfAMutatedStreamKeepsItsMutatedPast(t *testing.T) {
	s, err := NewStream(mutationTestFacts(rand.New(rand.NewPCG(9, 2)), 30))
	if err != nil {
		t.Fatal(err)
	}
	times := s.DecisionTimes()
	early, late := times[1], times[len(times)-2]
	once, err := s.MutateFuture(delayAndNegate).After(early)
	if err != nil {
		t.Fatal(err)
	}
	twice, err := once.MutateFuture(delayAndNegate).After(late)
	if err != nil {
		t.Fatal(err)
	}
	want := mutatedAfterOracle(t, once, late, delayAndNegate)
	for i, f := range streamFacts(twice) {
		if f != want[i] {
			t.Fatalf("fact %d: %+v, want %+v", i, f, want[i])
		}
	}
}

func TestMutateFutureRejectsOnlyViolationsAfterTheCutoff(t *testing.T) {
	s, err := NewStream(mutationTestFacts(rand.New(rand.NewPCG(1, 4)), 30))
	if err != nil {
		t.Fatal(err)
	}
	times := s.DecisionTimes()
	breaks := times[3]
	mutation := s.MutateFuture(func(f Fact) Fact {
		if f.TS.SourceAvailable == int64(breaks.Micros()) {
			f.TS.SourceEvent, f.TS.SourceAvailable = 1, 1
		}
		return f
	})
	if _, err := mutation.After(times[2]); !errors.Is(err, ErrInvalidMutation) {
		t.Fatalf("a future fact moved before the cutoff must be rejected, got %v", err)
	}
	if _, err := mutation.After(breaks); err != nil {
		t.Fatalf("a mutation of the visible past is not used after its cutoff, got %v", err)
	}
	var none *Stream
	if got, err := none.MutateFuture(delayAndNegate).After(breaks); err != nil || got.Len() != 0 {
		t.Fatalf("a nil stream has no future to mutate, got %d facts, err %v", got.Len(), err)
	}
}
