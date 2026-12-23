package timeline

import "sort"

type FutureMutation struct {
	base         *Stream
	mutated      []Fact
	lastDisorder int
}

func (s *Stream) MutateFuture(mutate func(Fact) Fact) *FutureMutation {
	m := &FutureMutation{base: s, mutated: make([]Fact, s.Len())}
	for i := range m.mutated {
		m.mutated[i] = cloneFact(mutate(cloneFact(*s.at(i))))
		if i > 0 && factLess(m.mutated[i], m.mutated[i-1]) {
			m.lastDisorder = i
		}
	}
	return m
}

func (m *FutureMutation) After(cutoff DecisionTime) (*Stream, error) {
	split := m.base.firstIndex(func(f *Fact) bool { return f.TS.Available.Micros() > cutoff.Micros() })
	future := m.mutated[split:]
	for i := range future {
		if err := validateFactTS(future[i]); err != nil {
			return nil, err
		}
		if future[i].TS.Available.Micros() <= cutoff.Micros() {
			return nil, ErrInvalidMutation
		}
	}
	if m.lastDisorder > split {
		future = append([]Fact(nil), future...)
		sort.SliceStable(future, func(i, j int) bool { return factLess(future[i], future[j]) })
	}
	return &Stream{facts: m.base.prefix(split), future: future}, nil
}

func (s *Stream) prefix(n int) []Fact {
	if n == 0 {
		return nil
	}
	if n <= len(s.facts) {
		return s.facts[:n:n]
	}
	out := make([]Fact, n)
	for i := range out {
		out[i] = *s.at(i)
	}
	return out
}
