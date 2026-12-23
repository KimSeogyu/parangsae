package main

import (
	"fmt"
	"math/big"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ingest/opendart"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	filedFactorToleranceBps    int64 = 500
	resumptionAuctionMaxFactor int64 = 2
	splitDateConflictDays      int64 = 60
)

type kisFactorMove struct {
	prev       kis.DualDailyBar
	cur        kis.DualDailyBar
	filed      []opendart.CorpActionEvent
	acrossHalt bool
}

func filedPriceActionsIn(actions []opendart.CorpActionEvent, after, through timeline.Date) []opendart.CorpActionEvent {
	var filed []opendart.CorpActionEvent
	for _, ev := range actions {
		if (ev.Kind == opendart.ActionSplit || ev.Kind == opendart.ActionRightsIssue) && ev.EffectiveDate.After(after) && !ev.EffectiveDate.After(through) {
			filed = append(filed, ev)
		}
	}
	return filed
}

func (m kisFactorMove) factor() *big.Rat {
	cur := big.NewRat(m.cur.AdjClose.Ticks(), m.cur.Bar.RawClose.Ticks())
	return cur.Quo(cur, big.NewRat(m.prev.AdjClose.Ticks(), m.prev.Bar.RawClose.Ticks()))
}

func (m kisFactorMove) explainedRange() (*big.Rat, *big.Rat) {
	lo, hi := big.NewRat(1, 1), big.NewRat(1, 1)
	for _, ev := range m.filed {
		ratio := big.NewRat(ev.Num, ev.Den)
		if ev.Kind == opendart.ActionRightsIssue {
			hi.Mul(hi, ratio.Add(ratio, big.NewRat(1, 1)))
			continue
		}
		lo.Mul(lo, ratio)
		hi.Mul(hi, ratio)
	}
	if m.acrossHalt {
		return lo.Mul(lo, big.NewRat(1, resumptionAuctionMaxFactor)), hi.Mul(hi, big.NewRat(resumptionAuctionMaxFactor, 1))
	}
	if len(m.filed) > 0 {
		lo.Mul(lo, big.NewRat(fixed.BpsDenom-filedFactorToleranceBps, fixed.BpsDenom))
		hi.Mul(hi, big.NewRat(fixed.BpsDenom+filedFactorToleranceBps, fixed.BpsDenom))
	}
	return lo, hi
}

func (m kisFactorMove) requireExplained() error {
	if !m.prev.HasAdjFactor() || !m.cur.HasAdjFactor() || kis.ClassifyAdjFactorStep(m.prev, m.cur) == kis.AdjFactorFlat {
		return nil
	}
	f := m.factor()
	lo, hi := m.explainedRange()
	if f.Cmp(lo) >= 0 && f.Cmp(hi) <= 0 {
		return nil
	}
	return fmt.Errorf("%w: %s %s adjustment factor moved by %s since %s, but its %d filed SPLIT or RIGHTS actions explain only %s..%s", ErrUnmappedKISAdjFactorJump, m.cur.Bar.Symbol, m.cur.Bar.Date.ISO(), f.FloatString(4), m.prev.Bar.Date.ISO(), len(m.filed), lo.FloatString(4), hi.FloatString(4))
}

func requireDelistingInTradedUnits(lastTraded kis.DualDailyBar, actions []opendart.CorpActionEvent, delisted timeline.Date) error {
	if !lastTraded.Bar.RawClose.IsZero() && !lastTraded.HasAdjFactor() {
		return fmt.Errorf("%w: %s has no KIS adjusted close on any trade through %s, so a share count change before the DELIST on %s cannot be ruled out", ErrUnmappedKISAdjFactorJump, lastTraded.Bar.Symbol, lastTraded.Bar.Date.ISO(), delisted.ISO())
	}
	finalUnits := kis.DualDailyBar{Bar: pit.MarketBar{Symbol: lastTraded.Bar.Symbol, Date: delisted, RawClose: lastTraded.AdjClose}, AdjClose: lastTraded.AdjClose}
	move := kisFactorMove{prev: lastTraded, cur: finalUnits, filed: filedPriceActionsIn(actions, lastTraded.Bar.Date, delisted.AddDays(-1))}
	if err := move.requireExplained(); err != nil {
		return fmt.Errorf("%w; the DELIST cash_per_share counts the final shares, not the shares of the last collected trade, so widen --event-window or collect the full window", err)
	}
	return nil
}

func isSameSplit(a, b opendart.CorpActionEvent) bool {
	quotient := new(big.Rat).Quo(big.NewRat(a.Num, a.Den), big.NewRat(b.Num, b.Den))
	return quotient.Cmp(big.NewRat(fixed.BpsDenom-filedFactorToleranceBps, fixed.BpsDenom)) >= 0 &&
		quotient.Cmp(big.NewRat(fixed.BpsDenom+filedFactorToleranceBps, fixed.BpsDenom)) <= 0
}

func rejectSplitDateConflicts(filed, synthesized []opendart.CorpActionEvent) error {
	for _, derived := range synthesized {
		for _, ev := range filed {
			gap := ev.EffectiveDate.DaysSince(derived.EffectiveDate)
			if ev.Kind != opendart.ActionSplit || max(gap, -gap) > splitDateConflictDays || !isSameSplit(ev, derived) {
				continue
			}
			return fmt.Errorf("%w: %s KIS dates a SPLIT %d/%d on %s, but filing %s dates a SPLIT %d/%d on %s; the share count would change twice", ErrUnmappedKISAdjFactorJump, derived.StockCode, derived.Num, derived.Den, derived.EffectiveDate.ISO(), ev.RceptNo, ev.Num, ev.Den, ev.EffectiveDate.ISO())
		}
	}
	return nil
}
