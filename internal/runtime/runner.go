package runtime

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type runAcc struct {
	st           *RuntimeState
	res          RunResult
	cps          checkpointCollector
	rfCash       map[spec.Realm]map[spec.AssetID]fixed.Int128
	rfLastDay    map[spec.Realm]timeline.Date
	eqBuckets    map[int64]int
	verifiedBar  map[spec.InstrumentID]bool
	seenNotional map[string]fixed.Int128
	ep           episodeTracker
	extraTS      int
	lastExtraTS  int64
	cutoffHit    bool
	groupMutated bool
}

func Run(ctx context.Context, cfg RunConfig, src FactSource, s Strategy) (RunResult, error) {
	if ctx == nil || src == nil || s == nil {
		return RunResult{}, fmt.Errorf("runtime: nil ctx, src, or strategy")
	}
	defer func() { _ = src.Close() }()
	st, err := NewRuntimeState(cfg, s)
	if err != nil {
		return RunResult{}, err
	}
	acc := newRunAcc(st)
	if cfg.Mode == RunModeSimulatedBacktest {
		err = acc.runSimulated(ctx, src)
	} else {
		err = acc.runForensic(ctx, src)
	}
	if err != nil {
		return RunResult{}, err
	}
	if err := src.Err(); err != nil {
		return RunResult{}, err
	}
	return acc.finalize(), nil
}

func newRunAcc(st *RuntimeState) *runAcc {
	acc := &runAcc{
		st: st,
		res: RunResult{
			UnderlyingPnL: make(map[string]UnderlyingPnL), RejectReasonCounts: make(map[string]int),
			AllFillsVerifiedRaw: true, ConservationOK: true,
		},
		rfCash: make(map[spec.Realm]map[spec.AssetID]fixed.Int128), rfLastDay: make(map[spec.Realm]timeline.Date),
		eqBuckets: make(map[int64]int), verifiedBar: make(map[spec.InstrumentID]bool),
		seenNotional: make(map[string]fixed.Int128), ep: newEpisodeTracker(st),
	}
	for r, caps := range st.cfg.InitialCapital {
		acc.rfCash[r] = make(map[spec.AssetID]fixed.Int128, len(caps))
		for a, amt := range caps {
			acc.rfCash[r][a] = amt
		}
	}
	return acc
}

func (acc *runAcc) runForensic(ctx context.Context, src FactSource) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, ok := src.Next()
		if !ok {
			return nil
		}
		if acc.shouldStopCutoff(f.TS.SourceAvailable) {
			return nil
		}
		out, err := Step(acc.st, f)
		if err != nil {
			return err
		}
		acc.updateVerifiedFromFact(f)
		acc.ingestStepOutput(f.TS.SourceAvailable, f, out)
		isDec := f.Kind == timeline.FactHorizonWatermark && f.Flags&timeline.FactFlagDecisionBarrier != 0
		acc.recordBucketAndCutoff(f.TS.SourceAvailable, isDec, out)
	}
}

func (acc *runAcc) runSimulated(ctx context.Context, src FactSource) error {
	vm := NewVenueMechanics()
	var peeked *timeline.Fact
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		group, ts, ok := nextTimestampGroup(src, &peeked)
		if !ok {
			return nil
		}
		if acc.shouldStopCutoff(ts) {
			return nil
		}
		if err := acc.runTimestampGroup(vm, ts, group); err != nil {
			return err
		}
	}
}

func nextTimestampGroup(src FactSource, peeked **timeline.Fact) ([]timeline.Fact, int64, bool) {
	var first timeline.Fact
	if *peeked != nil {
		first, *peeked = **peeked, nil
	} else {
		f, ok := src.Next()
		if !ok {
			return nil, 0, false
		}
		first = f
	}
	ts := first.TS.SourceAvailable
	group := []timeline.Fact{first}
	for {
		f, ok := src.Next()
		if !ok {
			break
		}
		if f.TS.SourceAvailable != ts {
			cp := f
			*peeked = &cp
			break
		}
		group = append(group, f)
	}
	return group, ts, true
}

func (acc *runAcc) runTimestampGroup(vm *VenueMechanics, ts int64, group []timeline.Fact) error {
	acc.groupMutated = false
	if err := acc.step1PreOpen(vm, ts, group); err != nil {
		return err
	}
	acc.updateVerifiedFromGroup(group)
	if err := acc.applyGroupOuts(ts, group, vm.Step2aMatch); err != nil {
		return err
	}
	if err := acc.step2bCloseAndLiq(vm, ts, group); err != nil {
		return err
	}
	if err := acc.feedKinds(ts, group, timeline.FactBar, timeline.FactDisclosure); err != nil {
		return err
	}
	intents, hadDec, err := acc.step4Barrier(ts, group)
	if err != nil {
		return err
	}
	outs, err := vm.AcceptIntents(acc.st, ts, intents)
	if err != nil {
		return err
	}
	for _, o := range outs {
		acc.ingestStepOutput(ts, timeline.Fact{}, o)
	}
	acc.recordBucketAndCutoff(ts, hadDec, StepOutput{Intents: intents})
	return nil
}

func (acc *runAcc) step1PreOpen(vm *VenueMechanics, ts int64, group []timeline.Fact) error {
	for _, r := range acc.st.realms {
		if err := acc.accrueRealmDailyCosts(r, ts); err != nil {
			return err
		}
	}
	if err := acc.applyGroupOuts(ts, group, vm.HandleCorpActionLocksAndMarks); err != nil {
		return err
	}
	if err := acc.feedKinds(ts, group, timeline.FactUniverseStatus, timeline.FactFXRate); err != nil {
		return err
	}
	for _, r := range acc.st.realms {
		if err := acc.applyRealmSettlement(r, ts); err != nil {
			return err
		}
	}
	return nil
}

func (acc *runAcc) accrueRealmDailyCosts(r spec.Realm, ts int64) error {
	gl := acc.st.accounts[r]
	v, err := acc.st.cfg.Registry.Venue(r.VenueID)
	if err != nil {
		return err
	}
	rfAssets := make([]spec.AssetID, 0, len(v.RiskFreeRateBpsByCurrency))
	for asset := range v.RiskFreeRateBpsByCurrency {
		rfAssets = append(rfAssets, asset)
	}
	slices.Sort(rfAssets)
	for _, asset := range rfAssets {
		entries, err := gl.ApplyInterest(ledger.InterestPosting{AvailUs: ts, SleeveID: acc.st.cfg.DefaultSleeveID, Asset: asset, Marks: acc.st.markLookup, FX: acc.st.fxLookup})
		if err := ignoreStaleAccrualErr(err); err != nil {
			return err
		}
		acc.ingestStepOutput(ts, timeline.Fact{}, StepOutput{Journal: entries})
	}
	snap, err := gl.Snapshot()
	if err != nil {
		return nil
	}
	for _, id := range sortedInstrumentKeys(snap.LastBorrowAccrualUs) {
		entries, err := gl.ApplyBorrowFee(ledger.BorrowFeePosting{AvailUs: ts, SleeveID: acc.st.cfg.DefaultSleeveID, InstrumentID: id, Marks: acc.st.markLookup})
		if err := ignoreStaleAccrualErr(err); err != nil {
			return err
		}
		acc.ingestStepOutput(ts, timeline.Fact{}, StepOutput{Journal: entries})
	}
	return nil
}

func ignoreStaleAccrualErr(err error) error {
	if errors.Is(err, ledger.ErrStaleMark) || errors.Is(err, ledger.ErrStaleFX) {
		return nil
	}
	return err
}

func (acc *runAcc) step2bCloseAndLiq(vm *VenueMechanics, ts int64, group []timeline.Fact) error {
	for _, f := range group {
		if f.Kind >= timeline.FactBar && f.Kind <= timeline.FactBookL2Delta {
			if id, ok := acc.st.cfg.Interner.InstrumentByKey(f.InstrumentKey); ok {
				updateMarkAndFXFromFact(acc.st, f, id, ts)
			}
		}
	}
	if err := acc.feedKinds(ts, group, timeline.FactMarkIndex, timeline.FactFundingRate); err != nil {
		return err
	}
	if err := acc.applyGroupOuts(ts, group, vm.Step2bMOCAndAutoCover); err != nil {
		return err
	}
	return acc.evaluateLiquidation(vm, ts)
}

func (acc *runAcc) step4Barrier(ts int64, group []timeline.Fact) ([]BoundIntent, bool, error) {
	hasMarket := false
	var barrierFact *timeline.Fact
	for i := range group {
		f := &group[i]
		if f.Kind == timeline.FactHorizonWatermark && f.Flags&timeline.FactFlagDecisionBarrier != 0 {
			barrierFact = f
		} else if f.Kind >= timeline.FactUniverseStatus && f.Kind <= timeline.FactDisclosure && f.Flags&timeline.FactFlagWarmup == 0 {
			hasMarket = true
		}
	}
	if barrierFact == nil && !hasMarket {
		return nil, false, nil
	}
	f := timeline.NewHorizonWatermarkFact(timeline.Timestamps{SourceEvent: ts, SourceAvailable: ts, LocalReceived: ts}, 0, true)
	if barrierFact != nil {
		f = *barrierFact
	}
	out, err := Step(acc.st, f)
	if err != nil {
		return nil, false, err
	}
	acc.ingestStepOutput(ts, f, out)
	return out.Intents, f.Flags&timeline.FactFlagWarmup == 0, nil
}

func (acc *runAcc) feedKinds(ts int64, group []timeline.Fact, lo, hi timeline.FactKind) error {
	for _, f := range group {
		if f.Kind < lo || f.Kind > hi {
			continue
		}
		out, err := Step(acc.st, f)
		if err != nil {
			return err
		}
		acc.ingestStepOutput(ts, f, out)
	}
	return nil
}

func (acc *runAcc) applyGroupOuts(ts int64, group []timeline.Fact, fn func(*RuntimeState, int64, []timeline.Fact) ([]StepOutput, error)) error {
	outs, err := fn(acc.st, ts, group)
	if err != nil {
		return err
	}
	for _, o := range outs {
		acc.ingestStepOutput(ts, timeline.Fact{}, o)
	}
	return nil
}

func (acc *runAcc) recordBucketAndCutoff(ts int64, isDec bool, out StepOutput) {
	acc.res.RunEndAvailUs = max(acc.res.RunEndAvailUs, ts)
	if acc.st.cfg.PrefixHashCutoffUs > 0 && ts <= acc.st.cfg.PrefixHashCutoffUs {
		acc.res.PrefixRollingHash = acc.st.rollingHash
	}
	hasMut := acc.groupMutated || len(out.Intents) > 0 || len(out.Journal) > 0 || acc.anyRealmHalted()
	acc.cps.record(ts, acc.st.rollingHash, isDec, hasMut)
	acc.sampleEquityBucket(ts)
}
