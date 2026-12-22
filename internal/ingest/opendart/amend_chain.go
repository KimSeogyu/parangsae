package opendart

import (
	"parangsae/internal/event"
	"parangsae/internal/timeline"
)

const originalFilingDateToleranceDays = 3

type amendmentChain struct {
	origin      timeline.Date
	head        string
	headDate    timeline.Date
	terminal    bool
	offering    offeringKey
	offerStarts []timeline.Date
	touched     int
}

type chainCandidate struct {
	fam     event.Family
	role    filingRole
	rceptNo string
	filed   timeline.Date
	text    string
	claimed offeringKey
	order   int
}

func (cand chainCandidate) terminal() bool {
	return cand.role == roleTerminal || cand.role == roleTerminalAmendment
}

func (cand chainCandidate) linkable(c *amendmentChain) bool {
	return c.head < cand.rceptNo && (cand.role == roleTerminalAmendment || !c.terminal) && c.offering.admits(cand.claimed)
}

func (cand chainCandidate) recent(c *amendmentChain) bool {
	return cand.linkable(c) && cand.filed.DaysSince(c.headDate) <= 365
}

func (c *amendmentChain) hasOfferStart(start timeline.Date) bool {
	for _, s := range c.offerStarts {
		if s == start {
			return true
		}
	}
	return false
}

func (c *amendmentChain) extend(cand chainCandidate, current offeringKey) {
	c.head = cand.rceptNo
	c.headDate = cand.filed
	c.terminal = cand.terminal()
	c.offering = current
	c.touched = cand.order
	if cand.fam != event.FamilyTender || c.terminal {
		return
	}
	if start, ok := tenderOfferPeriodStart(cand.text); ok && !c.hasOfferStart(start) {
		c.offerStarts = append(c.offerStarts, start)
	}
}

func latestChain(chains []*amendmentChain, keep func(*amendmentChain) bool) *amendmentChain {
	var best *amendmentChain
	for _, c := range chains {
		if keep(c) && (best == nil || c.touched > best.touched) {
			best = c
		}
	}
	return best
}

func soleChain(chains []*amendmentChain, keep func(*amendmentChain) bool) *amendmentChain {
	var only *amendmentChain
	for _, c := range chains {
		if !keep(c) {
			continue
		}
		if only != nil {
			return nil
		}
		only = c
	}
	return only
}

func absDaysBetween(a, b timeline.Date) int64 {
	d := a.DaysSince(b)
	if d < 0 {
		return -d
	}
	return d
}

func anchoredParentChain(chains []*amendmentChain, cand chainCandidate) (*amendmentChain, bool) {
	if cand.fam == event.FamilyTender && cand.terminal() {
		start, ok := tenderOfferPeriodStart(cand.text)
		if !ok {
			return nil, false
		}
		if c := latestChain(chains, func(c *amendmentChain) bool { return cand.linkable(c) && c.hasOfferStart(start) }); c != nil {
			return c, true
		}
		return latestChain(chains, func(c *amendmentChain) bool { return cand.recent(c) && len(c.offerStarts) == 0 }), true
	}
	original, ok := declaredOriginalFilingDate(cand.text)
	if !ok {
		return nil, false
	}
	return soleChain(chains, func(c *amendmentChain) bool {
		return cand.linkable(c) && !c.origin.IsZero() && absDaysBetween(c.origin, original) <= originalFilingDateToleranceDays
	}), true
}

func selectParentChain(chains []*amendmentChain, cand chainCandidate) *amendmentChain {
	if c, anchored := anchoredParentChain(chains, cand); anchored {
		return c
	}
	switch cand.fam {
	case event.FamilyTender:
		return latestChain(chains, cand.recent)
	case event.FamilyRights:
		return soleChain(chains, cand.recent)
	}
	return nil
}
