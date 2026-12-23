package main

import (
	"context"
	"errors"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (r *liveRunner) newPollCycle(runCtx context.Context, now time.Time) *pollCycle {
	nowUs := max(timeline.UtcMicros(now.UTC().UnixMicro()), 1)
	todayDate := timeline.DateFromKSTMicros(nowUs)
	return &pollCycle{
		runCtx: runCtx, ctx: runCtx, nowUs: nowUs, todayDate: todayDate, todayCompact: todayDate.Compact(),
		windows: r.windows(now), spotCache: make(map[string]fixed.Price),
		mktCache: make(map[string]instrument.Market), texts: make(map[string]string),
	}
}

func (r *liveRunner) beginPollCycle(pc *pollCycle, now time.Time) {
	if resolvedDirty, err := r.resolveUnknownOrders(pc.ctx, now); err != nil {
		r.logger.Error("resolve Unknown orders failed", "date", pc.todayDate.ISO(), "err", err)
		pc.pollFailed = true
	} else if resolvedDirty {
		pc.stateDirty = true
	}
	if err := r.syncWorkingOrders(pc.ctx, pc.todayDate); err != nil {
		r.logger.Error("sync working orders failed", "date", pc.todayDate.ISO(), "err", err)
		pc.pollFailed = true
	}
	if r.rotateKSTDayAndPrune(pc.todayDate, pc.todayCompact) {
		pc.stateDirty = true
	}
}

func (r *liveRunner) settlePendingCash(pc *pollCycle) error {
	prevPending := len(r.led.Pending)
	if err := r.led.SettlePending(pc.todayDate); err != nil {
		r.logger.Error("settle pending cash failed", "date", pc.todayDate.ISO(), "err", err)
		return err
	}
	if len(r.led.Pending) != prevPending {
		pc.stateDirty = true
	}
	return nil
}

var errLiveIntradayPollFailed = errors.New("live: intraday poll cycle failed")

func (r *liveRunner) finishPollCycle(pc *pollCycle, failure error) error {
	if pc.stateDirty {
		if sErr := saveLiveSnapshot(r.ledgerStatePath, r.led, r.state); sErr != nil {
			r.logger.Error("persist ledger snapshot failed", "err", sErr)
			pc.pollFailed = true
		}
	}
	if pc.pollFailed {
		return failure
	}
	return nil
}

func (r *liveRunner) pollOnce(ctx context.Context, now time.Time) error {
	pc := r.newPollCycle(ctx, now)
	pollCtx, cancel := r.pollContext(ctx)
	defer cancel()
	pc.ctx = pollCtx
	r.beginPollCycle(pc, now)
	if err := r.verifySimHoldings(pc); err != nil {
		return r.finishPollCycle(pc, err)
	}
	if r.adapter != nil {
		return r.pollAdapter(pc, now)
	}
	if err := r.settlePendingCash(pc); err != nil {
		return err
	}
	if r.cleanupInactiveTargets() {
		pc.stateDirty = true
	}
	active := r.refreshFilingBook(pc)
	r.followHeldTenderOffers(pc)
	var candidates []evaluatedDisclosure
	for _, item := range active {
		pf, ok := r.parseActiveFiling(pc, item)
		if !ok || r.handleTenderDisclosure(pc, pf) {
			continue
		}
		if cand, ok := r.planEntryCandidate(pc, pf); ok {
			candidates = append(candidates, cand)
		}
	}
	r.dispatchDueExits(pc)
	r.dispatchEntryCandidates(pc, candidates)
	return r.finishPollCycle(pc, errLiveIntradayPollFailed)
}
