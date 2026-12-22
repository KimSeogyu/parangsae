package main

import (
	"context"
	"time"
)

const liveOrderMinRemaining = 15 * time.Second

func (r *liveRunner) pollContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if r.pollTimeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, r.pollTimeout)
}

func (pc *pollCycle) orderContext() (context.Context, context.CancelFunc) {
	if pc.runCtx.Err() != nil {
		return context.WithCancel(pc.runCtx)
	}
	deadline := time.Now().Add(liveOrderMinRemaining)
	if pollEnd, bounded := pc.ctx.Deadline(); bounded && pollEnd.After(deadline) {
		deadline = pollEnd
	}
	return context.WithDeadline(context.WithoutCancel(pc.runCtx), deadline)
}
