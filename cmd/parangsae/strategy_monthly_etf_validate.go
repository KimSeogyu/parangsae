package main

import (
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func validateMultiAssetETFManifest(meta forward.ManifestMeta) error {
	return validatePinnedUniverseManifest(meta, multiAssetETFUniverse)
}

func validateMultiAssetETFDevStream(meta forward.ManifestMeta, src runtime.FactSource) error {
	return validatePinnedUniverseDevStream(meta, src, multiAssetETFUniverse)
}

func validateSectorETFManifest(meta forward.ManifestMeta) error {
	return validatePinnedUniverseManifest(meta, sectorETFUniverse)
}

func validateSectorETFDevStream(meta forward.ManifestMeta, src runtime.FactSource) error {
	return validatePinnedUniverseDevStream(meta, src, sectorETFUniverse)
}

func validatePinnedUniverseManifest(meta forward.ManifestMeta, u pinnedETFUniverse) error {
	if meta.Interner == nil {
		return nil
	}
	hasKeys := len(meta.TradableInstrumentKeys) > 0
	for _, entry := range meta.Interner.Entries() {
		if hasKeys && !slices.Contains(meta.TradableInstrumentKeys, entry.Key) {
			continue
		}
		if entry.ID.MarketType == spec.MarketRegime || entry.ID.MarketType == spec.MarketFX {
			continue
		}
		if err := u.requireMember(entry.ID); err != nil {
			return err
		}
	}
	return nil
}

type pinnedValidateState struct {
	interner spec.InstrumentInterner
	universe pinnedETFUniverse
	seen     map[string]bool
	hist     totalReturnHistory
}

func validatePinnedUniverseDevStream(meta forward.ManifestMeta, src runtime.FactSource, u pinnedETFUniverse) error {
	if src == nil || meta.Interner == nil {
		return nil
	}
	st := &pinnedValidateState{
		interner: meta.Interner,
		universe: u,
		seen:     make(map[string]bool),
		hist:     totalReturnHistory{Series: make(map[string][]datedClose)},
	}
	opened := false
	var stepSession timeline.Date
	for {
		f, ok := src.Next()
		if !ok {
			break
		}
		d, err := st.step(f, &opened, stepSession)
		if err != nil {
			return err
		}
		if !d.IsZero() {
			stepSession = d
		}
	}
	return src.Err()
}

func (st *pinnedValidateState) step(f timeline.Fact, opened *bool, stepSession timeline.Date) (timeline.Date, error) {
	switch f.Kind {
	case timeline.FactBar:
		return st.validateBarFact(f)
	case timeline.FactCorpAction:
		return timeline.Date{}, st.validateCAFact(f)
	case timeline.FactHorizonWatermark:
		if f.Flags&timeline.FactFlagDecisionBarrier != 0 && !*opened && !stepSession.IsZero() {
			*opened = true
			return timeline.Date{}, st.universe.requireSeen(st.seen, lastCompletedMonth(stepSession))
		}
	}
	return timeline.Date{}, nil
}

func (st *pinnedValidateState) validateBarFact(f timeline.Fact) (timeline.Date, error) {
	id, ok := st.interner.InstrumentByKey(f.InstrumentKey)
	if !ok || id.IsZero() {
		return timeline.Date{}, nil
	}
	if err := st.universe.requireMember(id); err != nil {
		return timeline.Date{}, err
	}
	st.seen[id.NativeSymbol] = true
	b, has := f.Bar()
	if !has {
		return timeline.Date{}, nil
	}
	sb := stratBar{
		ID: id, Date: tradingDateForID(id, f.TS.SourceAvailable),
		Close: b.Close, Volume: b.Volume, Flags: b.Flags,
	}
	if isVerifiedTradedBar(sb) {
		st.hist.add(id.NativeSymbol, sb.Date, sb.Close)
	}
	return sb.Date, nil
}

func (st *pinnedValidateState) validateCAFact(f timeline.Fact) error {
	id, ok := st.interner.InstrumentByKey(f.InstrumentKey)
	act, okAct := f.CorpActionData()
	if !ok || !okAct || id.IsZero() {
		return nil
	}
	if err := st.universe.requireMember(id); err != nil {
		return err
	}
	switch act.Kind {
	case timeline.CorpActionCashDividend:
		return st.hist.applyDistribution(id.NativeSymbol, act.CashPerShare)
	case timeline.CorpActionSplit:
		if act.Num <= 0 || act.Den <= 0 {
			return fmt.Errorf("%w: %s split %d/%d", errETFHistoryInvalid, id.NativeSymbol, act.Num, act.Den)
		}
		return st.hist.rescale(id.NativeSymbol, act.Den, act.Num)
	case timeline.CorpActionDelist:
		delete(st.hist.Series, id.NativeSymbol)
		return nil
	default:
		return fmt.Errorf("%w: %s has unsupported corporate action kind %d", errETFHistoryInvalid, id.NativeSymbol, act.Kind)
	}
}
