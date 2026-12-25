package signal

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const csRankTieEps = 1e-12

type csMode uint8

const (
	csRank csMode = iota + 1
	csZScore
	csWinsorize
	csVolTarget
)

type VolTargetConfig struct {
	TargetVolBps, MaxWeightBps, MaxGrossBps fixed.SignedBps
	MaxAge                                  time.Duration
}

type pitEntry struct {
	Status    uint8 `json:"s"`
	Halted    bool  `json:"h"`
	LastBarUs int64 `json:"l"`
}

type csSnap struct {
	Spec   string                         `json:"sp"`
	Dedup  stepDeduper                    `json:"dd"`
	LastUs int64                          `json:"lu"`
	PIT    map[spec.InstrumentID]pitEntry `json:"pit,omitempty"`
	Src    []byte                         `json:"src"`
	Vol    []byte                         `json:"vol,omitempty"`
}

type csOperator struct {
	mode       csMode
	src, volOp CausalOperator
	maxAgeUs   int64
	limitBps   fixed.Bps
	cfg        VolTargetConfig
	specStr    string
	dedup      stepDeduper
	pit        map[spec.InstrumentID]*pitEntry
	lastStepUs int64
}

func NewCSRank(src CausalOperator, maxAge time.Duration) (CausalOperator, error) {
	return newSingleCS(csRank, src, maxAge, marshalCanonicalMap(map[string]any{"op": "cs_rank", "params": durationParams(maxAge), "src": nestedCanonicalSpec(src)}))
}

func NewCSZScore(src CausalOperator, maxAge time.Duration) (CausalOperator, error) {
	return newSingleCS(csZScore, src, maxAge, marshalCanonicalMap(map[string]any{"op": "cs_zscore", "params": durationParams(maxAge), "src": nestedCanonicalSpec(src)}))
}

func NewWinsorize(src CausalOperator, limitBps fixed.Bps, maxAge time.Duration) (CausalOperator, error) {
	if src == nil || maxAge <= 0 || limitBps.Int64() < 0 || limitBps.Int64() >= 5000 {
		return nil, ErrInvalidConfig
	}
	p := map[string]any{"limit_bps": limitBps.Int64(), "max_age_ns": maxAge.Nanoseconds()}
	op, err := newSingleCS(csWinsorize, src, maxAge, marshalCanonicalMap(map[string]any{"op": "winsorize", "params": p, "src": nestedCanonicalSpec(src)}))
	if err == nil {
		op.(*csOperator).limitBps = limitBps
	}
	return op, err
}

func NewVolTargetWeights(src, volOp CausalOperator, cfg VolTargetConfig) (CausalOperator, error) {
	if src == nil || volOp == nil || src == volOp || cfg.TargetVolBps.Int64() <= 0 || cfg.MaxWeightBps.Int64() < 0 || cfg.MaxGrossBps.Int64() < 0 || cfg.MaxAge <= 0 {
		return nil, ErrInvalidConfig
	}
	op, err := newSingleCS(csVolTarget, src, cfg.MaxAge, volTargetCanonicalSpec(src, volOp, cfg))
	if err == nil {
		cs := op.(*csOperator)
		cs.volOp, cs.cfg = volOp, cfg
	}
	return op, err
}

func newSingleCS(mode csMode, src CausalOperator, maxAge time.Duration, specStr string) (CausalOperator, error) {
	if src == nil || maxAge <= 0 {
		return nil, ErrInvalidConfig
	}
	return &csOperator{mode: mode, src: src, maxAgeUs: maxAge.Microseconds(), specStr: specStr, dedup: newStepDeduper(), pit: make(map[spec.InstrumentID]*pitEntry)}, nil
}

func (op *csOperator) Step(ev timeline.Causal[timeline.Fact], interner spec.InstrumentInterner) error {
	f, availUs := ev.Value(), ev.AvailableTs()
	dk := makeDedupKey(availUs, f)
	if op.dedup.contains(dk) {
		return nil
	}
	if err := op.src.Step(ev, interner); err != nil {
		return err
	}
	if op.volOp != nil {
		if err := op.volOp.Step(ev, interner); err != nil {
			return err
		}
	}
	if f.Kind == timeline.FactUniverseStatus || f.Kind == timeline.FactBar {
		if err := op.recordPIT(availUs, f, interner); err != nil {
			return err
		}
	}
	op.dedup.mark(dk)
	op.lastStepUs = max(op.lastStepUs, availUs)
	return nil
}

func (op *csOperator) recordPIT(availUs int64, f timeline.Fact, interner spec.InstrumentInterner) error {
	id, err := resolveInstrument(f.InstrumentKey, interner)
	if err != nil {
		return err
	}
	pe := op.pit[id]
	if pe == nil {
		pe = &pitEntry{}
		op.pit[id] = pe
	}
	if f.Kind == timeline.FactUniverseStatus {
		pe.Status, _ = f.UniverseStatus()
		return nil
	}
	pe.Halted, pe.LastBarUs = (f.Flags&(timeline.FactFlagBarHalted|timeline.FactFlagBarDelisted)) != 0, availUs
	return nil
}

func (op *csOperator) Ready() bool {
	if !op.src.Ready() || (op.mode == csVolTarget && (op.volOp == nil || !op.volOp.Ready())) {
		return false
	}
	if op.mode != csRank {
		return true
	}
	entries, err := op.filteredUpstream(op.src, op.lastStepUs)
	if err != nil {
		return errors.Is(err, ErrNonFiniteInput)
	}
	return len(entries) >= 2
}

func (op *csOperator) filteredUpstream(srcOp CausalOperator, availUs int64) ([]floatEntry, error) {
	raw, err := readOperatorFloatEntries(srcOp, availUs, op.pit)
	if err != nil {
		return nil, err
	}
	out := make([]floatEntry, 0, len(raw))
	for _, e := range raw {
		if !isFinite(e.val) {
			return nil, ErrNonFiniteInput
		}
		if pe := op.pit[e.id]; pe != nil && (pe.Status != timeline.UniverseListed || pe.Halted) {
			continue
		}
		if e.lastAvailUs <= availUs && availUs-e.lastAvailUs <= op.maxAgeUs {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b floatEntry) int { return compareInstrumentID(a.id, b.id) })
	return out, nil
}

func readOperatorFloatEntries(srcOp CausalOperator, availUs int64, pit map[spec.InstrumentID]*pitEntry) ([]floatEntry, error) {
	if fo, ok := srcOp.(floatOperator); ok {
		return fo.floatValues(availUs)
	}
	c, err := srcOp.QuantizedValue(availUs, fixed.RoundTrunc)
	if err != nil {
		return nil, err
	}
	var out []floatEntry
	var convErr error
	c.Value().Range(func(key uint32, id spec.InstrumentID, val fixed.Int128) bool {
		fv, err := int128ToFloat64(val)
		if err != nil {
			convErr = err
			return false
		}
		lu := c.AvailableTs()
		if pe := pit[id]; pe != nil && pe.LastBarUs > 0 {
			lu = pe.LastBarUs
		}
		out = append(out, floatEntry{key, id, fv, lu})
		return true
	})
	return out, convErr
}

func (op *csOperator) floatValues(availUs int64) ([]floatEntry, error) {
	if !op.Ready() {
		return nil, ErrNotReady
	}
	entries, err := op.filteredUpstream(op.src, availUs)
	if err != nil {
		return nil, err
	}
	switch op.mode {
	case csRank:
		return computeCSRank(entries), nil
	case csZScore:
		return computeCSZScore(entries), nil
	case csWinsorize:
		return computeWinsorize(entries, op.limitBps), nil
	case csVolTarget:
		volEntries, err := op.filteredUpstream(op.volOp, availUs)
		if err != nil {
			return nil, err
		}
		return computeVolTarget(entries, volEntries, op.cfg), nil
	}
	return nil, ErrInvalidConfig
}

func computeWinsorize(entries []floatEntry, limitBps fixed.Bps) []floatEntry {
	n, out := len(entries), slices.Clone(entries)
	if n < 2 || limitBps.Int64() == 0 {
		return out
	}
	sorted := make([]float64, n)
	for i, e := range entries {
		sorted[i] = e.val
	}
	slices.Sort(sorted)
	p := float64(limitBps.Int64()) / float64(fixed.BpsDenom)
	qLo, qHi := r7Interp(sorted, p*float64(n-1)), r7Interp(sorted, (1.0-p)*float64(n-1))
	for i := range out {
		out[i].val = min(qHi, max(qLo, out[i].val))
	}
	return out
}

func computeVolTarget(srcEntries, volEntries []floatEntry, cfg VolTargetConfig) []floatEntry {
	volMap := make(map[spec.InstrumentID]floatEntry, len(volEntries))
	for _, ve := range volEntries {
		volMap[ve.id] = ve
	}
	tv, mw, mg := float64(cfg.TargetVolBps.Int64())/float64(fixed.BpsDenom), float64(cfg.MaxWeightBps.Int64())/float64(fixed.BpsDenom), float64(cfg.MaxGrossBps.Int64())/float64(fixed.BpsDenom)
	out := make([]floatEntry, 0, len(srcEntries))
	var gSum, gCmp float64
	for _, se := range srcEntries {
		if ve, ok := volMap[se.id]; ok && ve.val > 0 {
			w := min(mw, max(-mw, (se.val/ve.val)*tv))
			out = append(out, floatEntry{se.key, se.id, w, min(se.lastAvailUs, ve.lastAvailUs)})
			gSum, gCmp = neumaierAdd(gSum, gCmp, math.Abs(w))
		}
	}
	if gross := gSum + gCmp; gross > mg && gross > 0 {
		for i := range out {
			out[i].val *= mg / gross
		}
	}
	return out
}

func (op *csOperator) QuantizedValue(availUs int64, mode fixed.RoundMode) (timeline.Causal[QuantizedVector], error) {
	if !op.Ready() {
		return timeline.Causal[QuantizedVector]{}, ErrNotReady
	}
	entries, err := op.floatValues(availUs)
	if err != nil {
		return timeline.Causal[QuantizedVector]{}, fmt.Errorf("%w", err)
	}
	return sealQuantized(availUs, entries, mode)
}

func (op *csOperator) CanonicalSpec() string { return op.specStr }

func (op *csOperator) Snapshot() ([]byte, error) {
	srcSnap, err := op.src.Snapshot()
	if err != nil {
		return nil, err
	}
	var volSnap []byte
	if op.volOp != nil {
		if volSnap, err = op.volOp.Snapshot(); err != nil {
			return nil, err
		}
	}
	pitMap := make(map[spec.InstrumentID]pitEntry, len(op.pit))
	for id, pe := range op.pit {
		pitMap[id] = *pe
	}
	return encodeSnap(csSnap{op.specStr, op.dedup.export(), op.lastStepUs, pitMap, srcSnap, volSnap})
}

func (op *csOperator) Restore(data []byte) error {
	var s csSnap
	if err := decodeSnap(data, &s); err != nil {
		return err
	}
	if s.Spec != op.specStr {
		return ErrInvalidConfig
	}
	if err := op.src.Restore(s.Src); err != nil {
		return err
	}
	if op.volOp != nil {
		if err := op.volOp.Restore(s.Vol); err != nil {
			return err
		}
	}
	op.dedup.initFrom(s.Dedup)
	op.lastStepUs = s.LastUs
	op.pit = make(map[spec.InstrumentID]*pitEntry, len(s.PIT))
	for id, pe := range s.PIT {
		cp := pe
		op.pit[id] = &cp
	}
	return nil
}
