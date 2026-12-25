package signal

import (
	"math"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const dayMicros int64 = 24 * 60 * 60 * 1_000_000

type Regime4AxisConfig struct {
	MinDwellDays, HamiltonBaselineWindow, RVShortWindow, RVLongWindow       int
	ERShortWindow, ERLongWindow, DrawdownWindow, CorrWindow                 int
	HamiltonP00Bps, HamiltonP11Bps                                          fixed.Bps
	HamiltonInitialSigmaBps, HamiltonSigmaFloorBps, HamiltonSigmaCeilingBps fixed.Bps
	HamiltonLowSigmaMultBps, HamiltonHighSigmaMultBps                       fixed.SignedBps
	InflationCorrBps, RiskOffBTCStockBps                                    fixed.SignedBps
	CarryRichAPRBps, CarryNeutralFloorAPRBps                                fixed.SignedBps
	EquityID, BondID, BTCID                                                 spec.InstrumentID
	FundingIDs                                                              []spec.InstrumentID
	FundingPeriodsPerYear                                                   int
	VIXSeries, VIX3MSeries                                                  string
}

type fundingSample struct {
	availUs int64
	rate    float64
}

type regimeOperator struct {
	cfg                                           Regime4AxisConfig
	minDwell, maxHist                             int
	specStr                                       string
	dedup                                         stepDeduper
	ham                                           *hamiltonFilter
	volHyst, trendHyst, corrHyst, carryHyst       hysteresisState
	crisisProb                                    float64
	eqCloses, eqRets, bondRets, btcRets           []float64
	prevBond, prevBTC, latestBond, latestBTC      float64
	latestVIX, latestVIX3M                        float64
	hasBond, hasBTC, hasVIX, hasVIX3M, needsRemap bool
	funding                                       map[spec.InstrumentID][]fundingSample
	fundingSet                                    map[spec.InstrumentID]bool
	synthKeys                                     map[string]uint32
}

func syntheticRegimeID(sym string) spec.InstrumentID {
	return spec.InstrumentID{VenueID: spec.VenueIDRegime, MarketType: spec.MarketRegime, NativeSymbol: sym}
}

func NewRegime4Axis(cfg Regime4AxisConfig) (CausalOperator, error) {
	if err := validateRegimeConfig(cfg); err != nil {
		return nil, err
	}
	minDwell, cfgCopy := max(1, cfg.MinDwellDays), cfg
	cfgCopy.FundingIDs = slices.Clone(cfg.FundingIDs)
	fSet := make(map[spec.InstrumentID]bool, len(cfgCopy.FundingIDs))
	for _, id := range cfgCopy.FundingIDs {
		fSet[id] = true
	}
	maxHist := max(122, cfg.HamiltonBaselineWindow+2, cfg.RVLongWindow+2, cfg.RVShortWindow+2, cfg.ERLongWindow+2, cfg.ERShortWindow+2, cfg.DrawdownWindow+2, cfg.CorrWindow+2)
	return &regimeOperator{
		cfg: cfgCopy, minDwell: minDwell, maxHist: maxHist, specStr: regime4AxisCanonicalSpec(cfgCopy, minDwell),
		dedup: newStepDeduper(), ham: newHamiltonFilter(cfgCopy),
		funding: make(map[spec.InstrumentID][]fundingSample, len(cfgCopy.FundingIDs)), fundingSet: fSet, synthKeys: make(map[string]uint32),
	}, nil
}

func validateRegimeConfig(cfg Regime4AxisConfig) error {
	if cfg.MinDwellDays < 0 || cfg.EquityID.IsZero() || cfg.EquityID.Validate() != nil || (len(cfg.FundingIDs) > 0 && cfg.FundingPeriodsPerYear <= 0) {
		return ErrInvalidConfig
	}
	for _, id := range []spec.InstrumentID{cfg.BondID, cfg.BTCID} {
		if !id.IsZero() && id.Validate() != nil {
			return ErrInvalidConfig
		}
	}
	for _, id := range cfg.FundingIDs {
		if id.IsZero() || id.Validate() != nil {
			return ErrInvalidConfig
		}
	}
	return validateRegimeParams(cfg)
}

func (op *regimeOperator) Step(ev timeline.Causal[timeline.Fact], interner spec.InstrumentInterner) error {
	f, availUs := ev.Value(), ev.AvailableTs()
	if interner != nil {
		for _, sym := range []string{"VOL", "TREND", "CORR", "CARRY", "CRISIS_PROB"} {
			if k, ok := interner.KeyFor(syntheticRegimeID(sym)); ok {
				op.synthKeys[sym] = k
			} else if op.needsRemap {
				delete(op.synthKeys, sym)
			}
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

func (op *regimeOperator) consumeFact(availUs int64, f timeline.Fact, interner spec.InstrumentInterner) error {
	switch f.Kind {
	case timeline.FactSeries:
		if meta, ok := f.SeriesMeta(); ok {
			val, err := int128ToFloat64(meta.Value)
			if err != nil {
				return err
			}
			if op.cfg.VIXSeries != "" && meta.Series == op.cfg.VIXSeries {
				op.latestVIX, op.hasVIX = val, true
			}
			if op.cfg.VIX3MSeries != "" && meta.Series == op.cfg.VIX3MSeries {
				op.latestVIX3M, op.hasVIX3M = val, true
			}
		}
	case timeline.FactFundingRate:
		return op.consumeFunding(availUs, f, interner)
	case timeline.FactBar:
		return op.consumeBar(availUs, f, interner)
	}
	return nil
}

func (op *regimeOperator) consumeFunding(availUs int64, f timeline.Fact, interner spec.InstrumentInterner) error {
	if len(op.cfg.FundingIDs) == 0 {
		return nil
	}
	id, err := resolveInstrument(f.InstrumentKey, interner)
	if err != nil || !op.fundingSet[id] {
		return err
	}
	rate, override, ok := f.FundingRate()
	if !ok {
		return nil
	}
	if f.Flags&timeline.FactFlagFundingSettledOverride != 0 {
		rate = override
	}
	val, err := int128ToFloat64(rate)
	if err != nil {
		return err
	}
	pts, keep := append(op.funding[id], fundingSample{availUs, val}), 0
	for keep < len(pts) && pts[keep].availUs < availUs-30*dayMicros {
		keep++
	}
	op.funding[id] = pts[keep:]
	return nil
}

func (op *regimeOperator) consumeBar(availUs int64, f timeline.Fact, interner spec.InstrumentInterner) error {
	bar, ok := f.Bar()
	if !ok {
		return nil
	}
	id, err := resolveInstrument(f.InstrumentKey, interner)
	if err != nil {
		return err
	}
	val, err := int128ToFloat64(bar.Close)
	if err != nil {
		return err
	}
	if !op.cfg.BondID.IsZero() && id == op.cfg.BondID && val > 0 {
		op.latestBond, op.hasBond = val, true
	}
	if !op.cfg.BTCID.IsZero() && id == op.cfg.BTCID && val > 0 {
		op.latestBTC, op.hasBTC = val, true
	}
	if id == op.cfg.EquityID {
		op.advanceEquityStep(availUs, val)
	}
	return nil
}

func (op *regimeOperator) advanceEquityStep(availUs int64, eqClose float64) {
	n, eqRet := len(op.eqCloses), math.NaN()
	if n > 0 && op.eqCloses[n-1] > 0 && eqClose > 0 {
		eqRet = eqClose/op.eqCloses[n-1] - 1.0
	}
	bRet, cRet := sampleRet(op.hasBond, op.latestBond, op.prevBond, n > 0), sampleRet(op.hasBTC, op.latestBTC, op.prevBTC, n > 0)
	if op.hasBond {
		op.prevBond = op.latestBond
	}
	if op.hasBTC {
		op.prevBTC = op.latestBTC
	}
	op.eqCloses = appendBounded(op.eqCloses, eqClose, op.maxHist)
	if n > 0 {
		op.eqRets, op.bondRets, op.btcRets = appendBounded(op.eqRets, eqRet, op.maxHist), appendBounded(op.bondRets, bRet, op.maxHist), appendBounded(op.btcRets, cRet, op.maxHist)
	}
	hamProb := op.ham.alphaHigh
	if n > 0 && isFinite(eqRet) {
		hamProb = op.ham.update(eqRet)
	}
	op.volHyst.update(op.evalVolAxis(hamProb), op.minDwell)
	op.trendHyst.update(evalTrendRegime(op.eqCloses, op.cfg), op.minDwell)
	op.corrHyst.update(op.classifyCorr(), op.minDwell)
	if hasCarry, rawCarry := evalCarryRegime(op.funding, op.cfg, availUs); hasCarry {
		op.carryHyst.update(rawCarry, op.minDwell)
	}
}

func (op *regimeOperator) evalVolAxis(hamProb float64) int {
	rvS, rvL := rollingVol252(op.eqRets, op.cfg.RVShortWindow), 0.0
	if len(op.eqRets) >= op.cfg.RVLongWindow {
		rvL = rollingVol252(op.eqRets, op.cfg.RVLongWindow)
	}
	volRatio, vix, vixSlope := 1.0, 0.0, 0.90
	if rvL > 1e-9 && rvS > 0 {
		volRatio = rvS / rvL
	}
	if op.hasVIX && op.latestVIX > 0 {
		vix = op.latestVIX
		if op.hasVIX3M && op.latestVIX3M > 0 {
			vixSlope = vix / op.latestVIX3M
		}
	}
	cp, rawVol := evalVolInputs(hamProb, vix, vixSlope, volRatio)
	op.crisisProb = cp
	return rawVol
}

func (op *regimeOperator) classifyCorr() int {
	if !op.cfg.BondID.IsZero() && rollingCorr(op.eqRets, op.bondRets, op.cfg.CorrWindow) > float64(op.cfg.InflationCorrBps.Int64())/float64(fixed.BpsDenom) {
		return 2
	}
	if !op.cfg.BTCID.IsZero() && rollingCorr(op.eqRets, op.btcRets, op.cfg.CorrWindow) > float64(op.cfg.RiskOffBTCStockBps.Int64())/float64(fixed.BpsDenom) {
		return 1
	}
	return 0
}

func (op *regimeOperator) Ready() bool {
	return len(op.eqCloses) >= max(2, op.cfg.RVShortWindow+1, op.cfg.ERShortWindow+1)
}

func (op *regimeOperator) QuantizedValue(availUs int64, mode fixed.RoundMode) (timeline.Causal[QuantizedVector], error) {
	if !op.Ready() {
		return timeline.Causal[QuantizedVector]{}, ErrNotReady
	}
	entries := []floatEntry{
		{op.synthKeys["VOL"], syntheticRegimeID("VOL"), float64(op.volHyst.Comm), 0},
		{op.synthKeys["TREND"], syntheticRegimeID("TREND"), float64(op.trendHyst.Comm), 0},
		{op.synthKeys["CORR"], syntheticRegimeID("CORR"), float64(op.corrHyst.Comm), 0},
		{op.synthKeys["CRISIS_PROB"], syntheticRegimeID("CRISIS_PROB"), op.crisisProb, 0},
	}
	if hasCarry, rawCarry := evalCarryRegime(op.funding, op.cfg, availUs); hasCarry {
		carryVal := rawCarry
		if op.carryHyst.Init {
			carryVal = op.carryHyst.Comm
		}
		entries = append(entries, floatEntry{op.synthKeys["CARRY"], syntheticRegimeID("CARRY"), float64(carryVal), 0})
	}
	return sealQuantized(availUs, entries, mode)
}

func (op *regimeOperator) CanonicalSpec() string { return op.specStr }

func (op *regimeOperator) Snapshot() ([]byte, error) {
	fn := make(map[spec.InstrumentID][]fundingSnap, len(op.funding))
	for id, pts := range op.funding {
		s := make([]fundingSnap, len(pts))
		for i, p := range pts {
			s[i] = fundingSnap{p.availUs, math.Float64bits(p.rate)}
		}
		fn[id] = s
	}
	return encodeSnap(regimeSnap{
		Spec: op.specStr, Dedup: op.dedup.export(),
		Hyst:    [4]hysteresisState{op.volHyst, op.trendHyst, op.corrHyst, op.carryHyst},
		Slices:  [5][]uint64{floatsToBits(op.ham.pastRets), floatsToBits(op.eqCloses), floatsToBits(op.eqRets), floatsToBits(op.bondRets), floatsToBits(op.btcRets)},
		Scalars: [8]uint64{math.Float64bits(op.ham.alphaHigh), math.Float64bits(op.crisisProb), math.Float64bits(op.prevBond), math.Float64bits(op.prevBTC), math.Float64bits(op.latestBond), math.Float64bits(op.latestBTC), math.Float64bits(op.latestVIX), math.Float64bits(op.latestVIX3M)},
		Flags:   [4]bool{op.hasBond, op.hasBTC, op.hasVIX, op.hasVIX3M}, Funding: fn, SynthKey: op.synthKeys,
	})
}

func (op *regimeOperator) Restore(data []byte) error {
	var s regimeSnap
	if err := decodeSnap(data, &s); err != nil {
		return err
	}
	if s.Spec != op.specStr {
		return ErrInvalidConfig
	}
	op.dedup.initFrom(s.Dedup)
	op.volHyst, op.trendHyst, op.corrHyst, op.carryHyst = s.Hyst[0], s.Hyst[1], s.Hyst[2], s.Hyst[3]
	op.ham.pastRets, op.eqCloses, op.eqRets, op.bondRets, op.btcRets = bitsToFloats(s.Slices[0]), bitsToFloats(s.Slices[1]), bitsToFloats(s.Slices[2]), bitsToFloats(s.Slices[3]), bitsToFloats(s.Slices[4])
	for i, p := range []*float64{&op.ham.alphaHigh, &op.crisisProb, &op.prevBond, &op.prevBTC, &op.latestBond, &op.latestBTC, &op.latestVIX, &op.latestVIX3M} {
		*p = math.Float64frombits(s.Scalars[i])
	}
	op.hasBond, op.hasBTC, op.hasVIX, op.hasVIX3M = s.Flags[0], s.Flags[1], s.Flags[2], s.Flags[3]
	op.funding = make(map[spec.InstrumentID][]fundingSample, len(s.Funding))
	for id, pts := range s.Funding {
		out := make([]fundingSample, len(pts))
		for i, p := range pts {
			out[i] = fundingSample{p.AvailUs, math.Float64frombits(p.Rate)}
		}
		op.funding[id] = out
	}
	op.synthKeys, op.needsRemap = s.SynthKey, true
	if op.synthKeys == nil {
		op.synthKeys = make(map[string]uint32)
	}
	return nil
}
