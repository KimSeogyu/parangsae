package signal

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type tsInstState struct {
	key                          uint32
	id                           spec.InstrumentID
	lastAvailUs                  int64
	count, head                  int
	ring                         []float64
	hasPrev, dirty               bool
	prevClose, ema, seedS, seedC float64
	cached                       float64
}

type tsInstSnap struct {
	Key   uint32            `json:"k"`
	ID    spec.InstrumentID `json:"id"`
	Last  int64             `json:"l"`
	Count int               `json:"c"`
	Ring  []uint64          `json:"r,omitempty"`
	Head  int               `json:"h"`
	Prev  bool              `json:"hp,omitempty"`
	Vals  [4]uint64         `json:"v"`
}

type tsSnap struct {
	Spec  string       `json:"sp"`
	Dedup stepDeduper  `json:"dd"`
	Insts []tsInstSnap `json:"in"`
}

type tsMode uint8

const (
	tsSMA tsMode = iota + 1
	tsEMA
	tsVol
	tsFunding
)

type tsOperator struct {
	mode                   tsMode
	window, periodsPerYear int
	maxAgeUs               int64
	specStr                string
	dedup                  stepDeduper
	insts                  map[spec.InstrumentID]*tsInstState
	needsRemap             bool
	readyCount             int
}

func NewSMA(window int) (CausalOperator, error) {
	return newTSOp(tsSMA, window, 1, canonSpec("sma", map[string]any{"window": window}))
}

func NewEMA(window int) (CausalOperator, error) {
	return newTSOp(tsEMA, window, 1, canonSpec("ema", map[string]any{"window": window}))
}

func NewVol(window, periodsPerYear int) (CausalOperator, error) {
	return newTSOp(tsVol, window, periodsPerYear, canonSpec("vol", map[string]any{"periods_per_year": periodsPerYear, "window": window}))
}

func NewFundingCarry(window, periodsPerYear int, maxAge time.Duration) (CausalOperator, error) {
	if maxAge <= 0 {
		return nil, ErrInvalidConfig
	}
	p := map[string]any{"max_age_ns": maxAge.Nanoseconds(), "periods_per_year": periodsPerYear, "window": window}
	op, err := newTSOp(tsFunding, window, periodsPerYear, canonSpec("funding_carry", p))
	if err == nil {
		op.(*tsOperator).maxAgeUs = maxAge.Microseconds()
	}
	return op, err
}

func newTSOp(mode tsMode, window, ppy int, specStr string) (CausalOperator, error) {
	if window <= 0 || ppy <= 0 {
		return nil, ErrInvalidConfig
	}
	return &tsOperator{mode: mode, window: window, periodsPerYear: ppy, specStr: specStr, dedup: newStepDeduper(), insts: make(map[spec.InstrumentID]*tsInstState)}, nil
}

func (op *tsOperator) Step(ev timeline.Causal[timeline.Fact], interner spec.InstrumentInterner) error {
	f, availUs := ev.Value(), ev.AvailableTs()
	if op.needsRemap && interner != nil {
		for id, st := range op.insts {
			st.key, _ = interner.KeyFor(id)
		}
		op.needsRemap = false
	}
	dk := makeDedupKey(availUs, f)
	if op.dedup.contains(dk) {
		return nil
	}
	if err := op.consumeFact(availUs, f, interner); err != nil {
		return err
	}
	op.dedup.mark(dk)
	return nil
}

func (op *tsOperator) consumeFact(availUs int64, f timeline.Fact, interner spec.InstrumentInterner) error {
	if (op.mode == tsFunding && f.Kind != timeline.FactFundingRate) || (op.mode != tsFunding && f.Kind != timeline.FactBar) {
		return nil
	}
	raw, ok := extractTSValue(op.mode, f)
	if !ok {
		return nil
	}
	id, err := resolveInstrument(f.InstrumentKey, interner)
	if err != nil {
		return err
	}
	val, err := int128ToFloat64(raw)
	if err != nil {
		return err
	}
	st := op.insts[id]
	if st == nil {
		st = &tsInstState{key: f.InstrumentKey, id: id}
		if op.mode != tsEMA {
			st.ring = make([]float64, 0, op.window)
		}
		op.insts[id] = st
	}
	if op.mode == tsVol {
		return op.updateVol(st, availUs, f.InstrumentKey, val)
	}
	st.lastAvailUs, st.key = availUs, f.InstrumentKey
	if op.mode == tsEMA {
		op.updateEMA(st, val)
		return nil
	}
	op.pushRing(st, val)
	return nil
}

func extractTSValue(mode tsMode, f timeline.Fact) (fixed.Int128, bool) {
	if mode == tsFunding {
		if f.Flags&timeline.FactFlagFundingSettledOverride != 0 {
			return fixed.Int128{}, false
		}
		rate, _, ok := f.FundingRate()
		return rate, ok
	}
	bar, ok := f.Bar()
	return bar.Close, ok
}

func (op *tsOperator) pushRing(st *tsInstState, val float64) {
	if len(st.ring) < op.window {
		st.ring = append(st.ring, val)
	} else {
		st.ring[st.head], st.head = val, (st.head+1)%op.window
	}
	wasReady := st.count >= op.window
	st.count++
	if !wasReady && st.count >= op.window {
		op.readyCount++
	}
	st.dirty = true
}

func (op *tsOperator) updateEMA(st *tsInstState, val float64) {
	wasReady := st.count >= op.window
	st.count++
	if st.count <= op.window {
		st.seedS, st.seedC = neumaierAdd(st.seedS, st.seedC, val)
		if st.count == op.window {
			st.ema = (st.seedS + st.seedC) / float64(op.window)
		}
	} else {
		alpha := 2.0 / float64(op.window+1)
		st.ema = mulAdd(alpha, val, (1.0-alpha)*st.ema)
	}
	if !wasReady && st.count >= op.window {
		op.readyCount++
	}
}

func (op *tsOperator) updateVol(st *tsInstState, availUs int64, key uint32, closeVal float64) error {
	if st.hasPrev {
		if st.prevClose <= 0 {
			return ErrNonFiniteInput
		}
		ret := closeVal/st.prevClose - 1.0
		if !isFinite(ret) {
			return ErrNonFiniteInput
		}
		op.pushRing(st, ret)
	}
	st.hasPrev, st.prevClose, st.lastAvailUs, st.key = true, closeVal, availUs, key
	return nil
}

func (op *tsOperator) Ready() bool { return op.readyCount > 0 }

func (op *tsOperator) floatValues(availUs int64) ([]floatEntry, error) {
	if !op.Ready() {
		return nil, ErrNotReady
	}
	out := make([]floatEntry, 0, len(op.insts))
	for _, st := range op.insts {
		if st.count < op.window || st.lastAvailUs > availUs || (op.maxAgeUs > 0 && availUs-st.lastAvailUs > op.maxAgeUs) {
			continue
		}
		v := op.computeInstValue(st)
		if !isFinite(v) {
			return nil, ErrNonFiniteInput
		}
		out = append(out, floatEntry{st.key, st.id, v, st.lastAvailUs})
	}
	slices.SortFunc(out, func(a, b floatEntry) int { return compareInstrumentID(a.id, b.id) })
	return out, nil
}

func (op *tsOperator) computeInstValue(st *tsInstState) float64 {
	if op.mode == tsEMA {
		return st.ema
	}
	if !st.dirty {
		return st.cached
	}
	var v float64
	switch op.mode {
	case tsSMA:
		v = neumaierSumSlice(st.ring) / float64(op.window)
	case tsFunding:
		v = (neumaierSumSlice(st.ring) / float64(op.window)) * float64(op.periodsPerYear)
	case tsVol:
		v = welfordSampleStd(st.ring) * math.Sqrt(float64(op.periodsPerYear))
	}
	st.cached, st.dirty = v, false
	return v
}

func (op *tsOperator) QuantizedValue(availUs int64, mode fixed.RoundMode) (timeline.Causal[QuantizedVector], error) {
	if !op.Ready() {
		return timeline.Causal[QuantizedVector]{}, ErrNotReady
	}
	entries, err := op.floatValues(availUs)
	if err != nil {
		return timeline.Causal[QuantizedVector]{}, fmt.Errorf("%w", err)
	}
	return sealQuantized(availUs, entries, mode)
}

func (op *tsOperator) CanonicalSpec() string { return op.specStr }

func (op *tsOperator) Snapshot() ([]byte, error) {
	insts := make([]tsInstSnap, 0, len(op.insts))
	for _, st := range op.insts {
		insts = append(insts, tsInstSnap{
			st.key, st.id, st.lastAvailUs, st.count, floatsToBits(st.ring), st.head, st.hasPrev,
			[4]uint64{math.Float64bits(st.prevClose), math.Float64bits(st.ema), math.Float64bits(st.seedS), math.Float64bits(st.seedC)},
		})
	}
	slices.SortFunc(insts, func(a, b tsInstSnap) int { return compareInstrumentID(a.ID, b.ID) })
	return encodeSnap(tsSnap{op.specStr, op.dedup.export(), insts})
}

func (op *tsOperator) Restore(data []byte) error {
	var s tsSnap
	if err := decodeSnap(data, &s); err != nil {
		return err
	}
	if s.Spec != op.specStr {
		return ErrInvalidConfig
	}
	op.dedup.initFrom(s.Dedup)
	insts, ready := make(map[spec.InstrumentID]*tsInstState, len(s.Insts)), 0
	for _, is := range s.Insts {
		st := &tsInstState{
			key: is.Key, id: is.ID, lastAvailUs: is.Last, count: is.Count, ring: bitsToFloats(is.Ring), head: is.Head,
			hasPrev: is.Prev, prevClose: math.Float64frombits(is.Vals[0]), ema: math.Float64frombits(is.Vals[1]),
			seedS: math.Float64frombits(is.Vals[2]), seedC: math.Float64frombits(is.Vals[3]), dirty: true,
		}
		if st.count >= op.window {
			ready++
		}
		insts[st.id] = st
	}
	op.insts, op.readyCount, op.needsRemap = insts, ready, true
	return nil
}

func countSigns(a, b, c float64) (int, int) {
	pos, neg := 0, 0
	for _, r := range []float64{a, b, c} {
		if r > 0 {
			pos++
		} else if r < 0 {
			neg++
		}
	}
	return pos, neg
}

func evalVolInputs(hamProb, vix, vixSlope, volRatio float64) (float64, int) {
	sVix := 0.0
	if vix > 0 {
		sVix = clamp01((vix - 16.0) / 20.0)
	}
	cp := clamp01(mulAdd(0.35, clamp01(hamProb), mulAdd(0.25, sVix, mulAdd(0.25, clamp01((vixSlope-0.88)/0.22), 0.15*clamp01((volRatio-0.90)/0.85)))))
	if cp >= 0.60 || (vix >= 28.0 && vixSlope >= 1.00) || (vixSlope >= 1.04 && hamProb >= 0.70) {
		return cp, 2
	}
	if cp >= 0.30 || vix >= 20.0 || volRatio >= 1.25 || hamProb >= 0.50 {
		return cp, 1
	}
	return cp, 0
}
