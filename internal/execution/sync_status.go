package execution

import (
	"context"
	"errors"
)

type statusMissError struct {
	err error
}

func (e *statusMissError) Error() string { return e.err.Error() }

func (e *statusMissError) Unwrap() error { return e.err }

func isTransientStatusError(err error) bool {
	return errors.Is(err, ErrStatusUnavailable) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func firstError(first, next error) error {
	if first != nil {
		return first
	}
	return next
}

func (g *GuardedExecutor) beginWorkingOrderSync() []string {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	cids := g.workingOrderCIDsLocked()
	working := make(map[string]bool, len(cids))
	for _, cid := range cids {
		working[cid] = true
	}
	for cid := range g.statusMisses {
		if !working[cid] {
			delete(g.statusMisses, cid)
		}
	}
	g.statusUnconfirmed = false
	return cids
}

func (g *GuardedExecutor) markStatusUnconfirmed() {
	g.stateMu.Lock()
	defer g.stateMu.Unlock()
	g.statusUnconfirmed = true
}

func (g *GuardedExecutor) recordStatusMissLocked(cid string) int {
	g.statusMisses[cid]++
	misses := g.statusMisses[cid]
	if misses < maxConsecutiveStatusMisses {
		g.statusUnconfirmed = true
	}
	return misses
}
