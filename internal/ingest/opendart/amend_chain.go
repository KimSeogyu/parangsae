package opendart

import (
	"github.com/KimSeogyu/parangsae/internal/event"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const declaredFilingDateToleranceDays = 3

type filingWindow struct {
	from, to timeline.Date
}

func (w filingWindow) covers(d timeline.Date) bool {
	return !w.to.IsZero() && !d.Before(w.from) && !d.After(w.to)
}

type amendmentChain struct {
	original    filingWindow
	head        string
	headDate    timeline.Date
	terminal    bool
	offering    offeringKey
	offerStarts []timeline.Date
	touched     int
}

type chainCandidate struct {
	fam       event.Family
	role      filingRole
	rceptNo   string
	filed     timeline.Date
	submitted timeline.Date
	text      string
	claimed   offeringKey
	order     int
}

func (cand chainCandidate) originalFilingWindow() filingWindow {
	if cand.role == roleInitial {
		return filingWindow{from: instrument.AddKRXTradingDays(cand.submitted, -1), to: cand.filed}
	}
	declared, ok := declaredOriginalFilingDate(cand.text)
	if !ok {
		return filingWindow{}
	}
	return filingWindow{from: declared.AddDays(-declaredFilingDateToleranceDays), to: declared.AddDays(declaredFilingDateToleranceDays)}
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
	declared, ok := declaredOriginalFilingDate(cand.text)
	if !ok {
		return nil, false
	}
	return soleChain(chains, func(c *amendmentChain) bool {
		return cand.linkable(c) && c.original.covers(declared)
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
