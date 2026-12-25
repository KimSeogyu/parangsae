package forward

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	ErrHoldoutUnsupported   = errors.New("forward: holdout unsupported on in-memory fact factory")
	ErrHoldoutTokenConsumed = errors.New("forward: holdout unlock token already consumed")
)

type HoldoutUnlockToken struct {
	preregSHA256          string
	hypothesisID          string
	assetClass            spec.AssetClass
	holdoutManifestSHA256 string
	consumed              atomic.Bool
}

func NewHoldoutUnlockToken(preregSHA256, hypothesisID string, assetClass spec.AssetClass, holdoutManifestSHA256 string) (*HoldoutUnlockToken, error) {
	prereg := strings.ToLower(strings.TrimSpace(preregSHA256))
	hyp := strings.TrimSpace(hypothesisID)
	manifestSHA := strings.ToLower(strings.TrimSpace(holdoutManifestSHA256))
	if prereg == "" || hyp == "" || !assetClass.Valid() || manifestSHA == "" {
		return nil, fmt.Errorf("%w: invalid holdout unlock token inputs", ErrInvalidEntry)
	}
	return &HoldoutUnlockToken{
		preregSHA256:          prereg,
		hypothesisID:          hyp,
		assetClass:            assetClass,
		holdoutManifestSHA256: manifestSHA,
	}, nil
}

func (t *HoldoutUnlockToken) Consume(manifestSHA256 string) error {
	if t == nil {
		return fmt.Errorf("%w: nil holdout unlock token", ErrInvalidEntry)
	}
	want := strings.ToLower(strings.TrimSpace(manifestSHA256))
	if want == "" || t.holdoutManifestSHA256 != want {
		return fmt.Errorf("%w: holdout unlock token manifest mismatch", ErrHashMismatch)
	}
	if !t.consumed.CompareAndSwap(false, true) {
		return ErrHoldoutTokenConsumed
	}
	return nil
}

func (t *HoldoutUnlockToken) PreregSHA256() string          { return t.preregSHA256 }
func (t *HoldoutUnlockToken) HypothesisID() string          { return t.hypothesisID }
func (t *HoldoutUnlockToken) AssetClass() spec.AssetClass   { return t.assetClass }
func (t *HoldoutUnlockToken) HoldoutManifestSHA256() string { return t.holdoutManifestSHA256 }

type RangeFilter struct {
	MinAvailUs     int64
	MaxAvailUs     int64
	Kinds          []timeline.FactKind
	InstrumentKeys []uint32
}

type QuarantinedDisclosureMeta struct {
	RceptNo      string   `json:"rcept_no"`
	Family       string   `json:"family"`
	UnreadFields []string `json:"unread_fields"`
}

type ManifestMeta struct {
	ManifestSHA256           string
	Split                    string
	AssetClass               spec.AssetClass
	BarInterval              string
	HoldoutStart             string
	HoldoutEnd               string
	Interner                 spec.InstrumentInterner
	PresentKinds             []timeline.FactKind
	SeriesIDs                []string
	DisclosureRceptNos       []string
	DisclosureInstrumentKeys []uint32
	QuarantinedDisclosures   []QuarantinedDisclosureMeta
	TradableInstrumentKeys   []uint32
	MinAvailUs               int64
	MaxAvailUs               int64
}

type FactIterator interface {
	Next() (timeline.Fact, bool)
	Err() error
	Close() error
}

type FactIteratorFactory interface {
	InspectManifest(manifestPath string) (ManifestMeta, error)
	Open(manifestPath string, filter RangeFilter) (FactIterator, ManifestMeta, error)
	OpenHoldout(token *HoldoutUnlockToken, manifestPath string, filter RangeFilter) (FactIterator, ManifestMeta, error)
	Close() error
}

func cloneManifestMeta(meta ManifestMeta) ManifestMeta {
	out := meta
	out.PresentKinds = slices.Clone(meta.PresentKinds)
	out.SeriesIDs = slices.Clone(meta.SeriesIDs)
	out.DisclosureRceptNos = slices.Clone(meta.DisclosureRceptNos)
	out.DisclosureInstrumentKeys = slices.Clone(meta.DisclosureInstrumentKeys)
	out.TradableInstrumentKeys = slices.Clone(meta.TradableInstrumentKeys)
	if meta.QuarantinedDisclosures != nil {
		out.QuarantinedDisclosures = make([]QuarantinedDisclosureMeta, len(meta.QuarantinedDisclosures))
		for i, q := range meta.QuarantinedDisclosures {
			out.QuarantinedDisclosures[i] = QuarantinedDisclosureMeta{
				RceptNo:      q.RceptNo,
				Family:       q.Family,
				UnreadFields: slices.Clone(q.UnreadFields),
			}
		}
	}
	return out
}

type memoryFactIteratorFactory struct {
	meta      ManifestMeta
	stream    *timeline.Stream
	streamErr error
}

func NewMemoryFactIteratorFactory(facts []timeline.Fact, meta ManifestMeta) FactIteratorFactory {
	stream, err := timeline.NewStream(facts)
	return &memoryFactIteratorFactory{
		meta:      cloneManifestMeta(meta),
		stream:    stream,
		streamErr: err,
	}
}

func (f *memoryFactIteratorFactory) InspectManifest(_ string) (ManifestMeta, error) {
	if f == nil {
		return ManifestMeta{}, fmt.Errorf("%w: nil fact iterator factory", ErrInvalidEntry)
	}
	return cloneManifestMeta(f.meta), nil
}

func (f *memoryFactIteratorFactory) Open(_ string, filter RangeFilter) (FactIterator, ManifestMeta, error) {
	if f == nil {
		return nil, ManifestMeta{}, fmt.Errorf("%w: nil fact iterator factory", ErrInvalidEntry)
	}
	if f.streamErr != nil {
		return nil, ManifestMeta{}, f.streamErr
	}
	if f.meta.Split != "" && f.meta.Split != "dev" {
		return nil, ManifestMeta{}, fmt.Errorf("%w: cannot open split %q without holdout token", ErrInvalidEntry, f.meta.Split)
	}
	if filter.MaxAvailUs > 0 && filter.MinAvailUs > 0 && filter.MaxAvailUs < filter.MinAvailUs {
		return nil, ManifestMeta{}, fmt.Errorf("%w: reversed range filter [%d, %d]", ErrInvalidEntry, filter.MinAvailUs, filter.MaxAvailUs)
	}
	filtered := filterStreamFacts(f.stream, filter)
	return &memoryFactIterator{facts: filtered}, cloneManifestMeta(f.meta), nil
}

func (*memoryFactIteratorFactory) OpenHoldout(_ *HoldoutUnlockToken, _ string, _ RangeFilter) (FactIterator, ManifestMeta, error) {
	return nil, ManifestMeta{}, ErrHoldoutUnsupported
}

func (*memoryFactIteratorFactory) Close() error {
	return nil
}

func filterStreamFacts(stream *timeline.Stream, filter RangeFilter) []timeline.Fact {
	if stream == nil || stream.Len() == 0 {
		return nil
	}
	last, ok := stream.LastAvailable()
	if !ok {
		return nil
	}
	all := stream.CausalSlice(timeline.NewDecisionTime(last.Micros()))
	out := make([]timeline.Fact, 0, len(all))
	for _, c := range all {
		fact := c.Value()
		if factMatchesFilter(fact, filter) {
			out = append(out, fact)
		}
	}
	return out
}

func factMatchesFilter(fact timeline.Fact, filter RangeFilter) bool {
	if filter.MinAvailUs > 0 && fact.TS.SourceAvailable < filter.MinAvailUs {
		return false
	}
	if filter.MaxAvailUs > 0 && fact.TS.SourceAvailable > filter.MaxAvailUs {
		return false
	}
	if len(filter.Kinds) > 0 && !slices.Contains(filter.Kinds, fact.Kind) {
		return false
	}
	if len(filter.InstrumentKeys) > 0 && !slices.Contains(filter.InstrumentKeys, fact.InstrumentKey) {
		return false
	}
	return true
}

type memoryFactIterator struct {
	facts  []timeline.Fact
	idx    int
	closed bool
}

func (it *memoryFactIterator) Next() (timeline.Fact, bool) {
	if it.closed || it.idx >= len(it.facts) {
		return timeline.Fact{}, false
	}
	fact := it.facts[it.idx]
	it.idx++
	return fact, true
}

func (*memoryFactIterator) Err() error {
	return nil
}

func (it *memoryFactIterator) Close() error {
	it.closed = true
	it.facts = nil
	return nil
}
