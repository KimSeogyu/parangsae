package parquet

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

type manifestInterner struct {
	byKey   map[uint32]spec.InstrumentID
	byID    map[spec.InstrumentID]uint32
	boards  map[spec.InstrumentID]spec.Board
	entries []spec.InternedInstrument
}

func newManifestInterner(entries []spec.InternedInstrument) (*manifestInterner, error) {
	m := &manifestInterner{
		byKey: make(map[uint32]spec.InstrumentID, len(entries)), byID: make(map[spec.InstrumentID]uint32, len(entries)),
		boards: make(map[spec.InstrumentID]spec.Board, len(entries)), entries: slices.Clone(entries),
	}
	for _, e := range entries {
		if e.Key == 0 || e.ID.Validate() != nil || !e.Board.Valid() || m.byID[e.ID] != 0 || !m.byKey[e.Key].IsZero() {
			return nil, fmt.Errorf("%w: invalid or duplicate instrument %+v", errInvalidManifest, e)
		}
		m.byKey[e.Key], m.byID[e.ID], m.boards[e.ID] = e.ID, e.Key, e.Board
	}
	slices.SortFunc(m.entries, func(a, b spec.InternedInstrument) int { return cmp.Compare(a.Key, b.Key) })
	return m, nil
}

func (m *manifestInterner) InstrumentByKey(k uint32) (spec.InstrumentID, bool) {
	id, ok := m.byKey[k]
	return id, ok
}
func (m *manifestInterner) KeyFor(id spec.InstrumentID) (uint32, bool) {
	k, ok := m.byID[id]
	return k, ok
}
func (m *manifestInterner) BoardFor(id spec.InstrumentID) (spec.Board, bool) {
	b, ok := m.boards[id]
	return b, ok
}
func (m *manifestInterner) Entries() []spec.InternedInstrument { return slices.Clone(m.entries) }
