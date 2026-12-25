package signal

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	ErrNotReady       = errors.New("signal: operator not ready")
	ErrInvalidConfig  = errors.New("signal: invalid operator config")
	ErrNonFiniteInput = errors.New("signal: non-finite input")
)

type quantizedEntry struct {
	key uint32
	id  spec.InstrumentID
	val fixed.Int128
}

type QuantizedVector struct{ entries []quantizedEntry }

func newQuantizedVector(entries []quantizedEntry) QuantizedVector {
	cp := slices.Clone(entries)
	slices.SortFunc(cp, func(a, b quantizedEntry) int { return compareInstrumentID(a.id, b.id) })
	return QuantizedVector{entries: cp}
}

func (v QuantizedVector) Get(id spec.InstrumentID) (fixed.Int128, bool) {
	idx, ok := slices.BinarySearchFunc(v.entries, id, func(e quantizedEntry, t spec.InstrumentID) int {
		return compareInstrumentID(e.id, t)
	})
	if !ok {
		return fixed.Int128{}, false
	}
	return v.entries[idx].val, true
}

func (v QuantizedVector) Keys() []spec.InstrumentID {
	out := make([]spec.InstrumentID, len(v.entries))
	for i, e := range v.entries {
		out[i] = e.id
	}
	return out
}

func (v QuantizedVector) Range(fn func(key uint32, id spec.InstrumentID, val fixed.Int128) bool) {
	for _, e := range v.entries {
		if !fn(e.key, e.id, e.val) {
			return
		}
	}
}

type CausalOperator interface {
	Step(ev timeline.Causal[timeline.Fact], interner spec.InstrumentInterner) error
	Ready() bool
	QuantizedValue(availUs int64, mode fixed.RoundMode) (timeline.Causal[QuantizedVector], error)
	CanonicalSpec() string
	Snapshot() ([]byte, error)
	Restore([]byte) error
}

type floatEntry struct {
	key         uint32
	id          spec.InstrumentID
	val         float64
	lastAvailUs int64
}

type floatOperator interface {
	floatValues(availUs int64) ([]floatEntry, error)
}

func compareInstrumentID(a, b spec.InstrumentID) int {
	return cmp.Or(cmp.Compare(a.VenueID, b.VenueID), cmp.Compare(a.MarketType, b.MarketType), cmp.Compare(a.NativeSymbol, b.NativeSymbol))
}

func mulAdd(a, b, c float64) float64 { return float64(a*b) + c }
func isFinite(v float64) bool        { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func clamp01(v float64) float64      { return min(1.0, max(0.0, v)) }

func int128ToFloat64(v fixed.Int128) (float64, error) {
	if v.IsZero() {
		return 0, nil
	}
	absV, err := v.Abs()
	if err != nil {
		return 0, fmt.Errorf("signal: int128 abs overflow: %w", err)
	}
	b := absV.Bytes16()
	f := mulAdd(float64(binary.BigEndian.Uint64(b[0:8])), math.Ldexp(1, 64), float64(binary.BigEndian.Uint64(b[8:16]))) / float64(fixed.Scale)
	if v.Sign() < 0 {
		f = -f
	}
	if !isFinite(f) {
		return 0, ErrNonFiniteInput
	}
	return f, nil
}

func float64ToInt128(v float64, mode fixed.RoundMode) (fixed.Int128, error) {
	if !isFinite(v) {
		return fixed.Int128{}, ErrNonFiniteInput
	}
	if v == 0 {
		return fixed.Int128{}, nil
	}
	return fixed.ParseQuantize(strconv.FormatFloat(v, 'g', -1, 64), fixed.Int128{}, mode)
}

func sealQuantized(availUs int64, entries []floatEntry, mode fixed.RoundMode) (timeline.Causal[QuantizedVector], error) {
	if mode > fixed.RoundCeil {
		return timeline.Causal[QuantizedVector]{}, ErrInvalidConfig
	}
	qEntries := make([]quantizedEntry, 0, len(entries))
	for _, e := range entries {
		q, err := float64ToInt128(e.val, mode)
		if err != nil {
			return timeline.Causal[QuantizedVector]{}, fmt.Errorf("%w", err)
		}
		qEntries = append(qEntries, quantizedEntry{e.key, e.id, q})
	}
	return timeline.SealDerived(availUs, newQuantizedVector(qEntries)), nil
}

type factDedupKey struct {
	AvailUs       int64             `json:"a"`
	SourceEvent   int64             `json:"e"`
	InstrumentKey uint32            `json:"k"`
	Kind          timeline.FactKind `json:"t"`
	IngestSeq     uint64            `json:"s"`
	Discriminator string            `json:"d"`
}

type stepDeduper struct {
	LastAvailUs int64 `json:"la"`
	seen        map[factDedupKey]struct{}
	Keys        []factDedupKey `json:"keys,omitempty"`
}

func newStepDeduper() stepDeduper                   { return stepDeduper{seen: make(map[factDedupKey]struct{})} }
func (d *stepDeduper) contains(k factDedupKey) bool { _, ok := d.seen[k]; return ok }

func makeDedupKey(availUs int64, f timeline.Fact) factDedupKey {
	return factDedupKey{availUs, f.TS.SourceEvent, f.InstrumentKey, f.Kind, f.TS.IngestSeq, timeline.FactDiscriminator(f)}
}

func (d *stepDeduper) mark(key factDedupKey) {
	if d.seen == nil {
		d.seen = make(map[factDedupKey]struct{})
	}
	if key.AvailUs > d.LastAvailUs {
		if len(d.seen) > 2048 {
			for k := range d.seen {
				if k.AvailUs < key.AvailUs {
					delete(d.seen, k)
				}
			}
		}
		d.LastAvailUs = key.AvailUs
	}
	d.seen[key] = struct{}{}
}

func (d *stepDeduper) export() stepDeduper {
	keys := make([]factDedupKey, 0, len(d.seen))
	for k := range d.seen {
		if k.AvailUs == d.LastAvailUs {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b factDedupKey) int {
		return cmp.Or(cmp.Compare(a.AvailUs, b.AvailUs), cmp.Compare(a.SourceEvent, b.SourceEvent),
			cmp.Compare(a.InstrumentKey, b.InstrumentKey), cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.IngestSeq, b.IngestSeq), cmp.Compare(a.Discriminator, b.Discriminator))
	})
	return stepDeduper{LastAvailUs: d.LastAvailUs, Keys: keys}
}

func (d *stepDeduper) initFrom(src stepDeduper) {
	d.LastAvailUs = src.LastAvailUs
	d.seen = make(map[factDedupKey]struct{}, len(src.Keys))
	for _, k := range src.Keys {
		d.seen[k] = struct{}{}
	}
}

func resolveInstrument(key uint32, interner spec.InstrumentInterner) (spec.InstrumentID, error) {
	if interner == nil || key == 0 {
		return spec.InstrumentID{}, ErrInvalidConfig
	}
	id, ok := interner.InstrumentByKey(key)
	if !ok || id.IsZero() {
		return spec.InstrumentID{}, ErrInvalidConfig
	}
	return id, nil
}

func neumaierAdd(sum, comp, x float64) (float64, float64) {
	t := sum + x
	if math.Abs(sum) >= math.Abs(x) {
		return t, comp + (sum - t) + x
	}
	return t, comp + (x - t) + sum
}

func neumaierSumSlice(vals []float64) float64 {
	var sum, comp float64
	for _, v := range vals {
		sum, comp = neumaierAdd(sum, comp, v)
	}
	return sum + comp
}

func welfordSampleStd(vals []float64) float64 {
	if len(vals) < 2 {
		return 0
	}
	var mean, m2 float64
	for i, x := range vals {
		d := x - mean
		mean += d / float64(i+1)
		m2 = mulAdd(d, x-mean, m2)
	}
	if m2 <= 0 {
		return 0
	}
	return math.Sqrt(m2 / float64(len(vals)-1))
}

func floatsToBits(vs []float64) []uint64 {
	out := make([]uint64, len(vs))
	for i, v := range vs {
		out[i] = math.Float64bits(v)
	}
	return out
}

func bitsToFloats(bs []uint64) []float64 {
	out := make([]float64, len(bs))
	for i, b := range bs {
		out[i] = math.Float64frombits(b)
	}
	return out
}

type hysteresisState struct {
	Init bool `json:"i"`
	Comm int  `json:"c"`
	Pend int  `json:"p"`
	Days int  `json:"d"`
}

func (h *hysteresisState) update(raw, minDwell int) {
	if !h.Init {
		h.Init, h.Comm, h.Pend, h.Days = true, raw, raw, 0
		return
	}
	if raw == h.Comm {
		h.Pend, h.Days = raw, 0
		return
	}
	if raw == h.Pend {
		h.Days++
	} else {
		h.Pend, h.Days = raw, 1
	}
	if h.Days >= minDwell {
		h.Comm, h.Days = raw, 0
	}
}

func computeCSRank(entries []floatEntry) []floatEntry {
	n := len(entries)
	if n < 2 {
		return nil
	}
	type iv struct {
		i int
		v float64
	}
	sorted := make([]iv, n)
	for i, e := range entries {
		sorted[i] = iv{i, e.val}
	}
	slices.SortStableFunc(sorted, func(a, b iv) int { return cmp.Compare(a.v, b.v) })
	out := slices.Clone(entries)
	for i := 0; i < n; {
		j := i + 1
		for j < n && sorted[j].v-sorted[i].v <= csRankTieEps {
			j++
		}
		norm := (0.5 * float64(i+j-1)) / float64(n-1)
		for k := i; k < j; k++ {
			out[sorted[k].i].val = norm
		}
		i = j
	}
	return out
}

func computeCSZScore(entries []floatEntry) []floatEntry {
	n, out := len(entries), slices.Clone(entries)
	var mean, m2 float64
	for i, e := range entries {
		d := e.val - mean
		mean += d / float64(i+1)
		m2 = mulAdd(d, e.val-mean, m2)
	}
	if n < 2 || m2 <= 0 {
		for i := range out {
			out[i].val = 0
		}
		return out
	}
	std := math.Sqrt(m2 / float64(n-1))
	for i := range out {
		out[i].val = (out[i].val - mean) / std
	}
	return out
}

func encodeSnap(v any) ([]byte, error)      { return json.Marshal(v) }
func decodeSnap(data []byte, dst any) error { return json.Unmarshal(data, dst) }
