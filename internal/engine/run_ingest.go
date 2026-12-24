package engine

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (rs *runState) ingestStepFacts(dt timeline.DecisionTime) (timeline.Date, error) {
	rs.stepFacts = rs.stepFacts[:0]
	rs.stepBars = rs.stepBars[:0]
	rs.stepActions = rs.stepActions[:0]
	rs.books.beginStep()
	var explicitDate timeline.Date
	for {
		cf, ok := rs.cur.NextAt(dt)
		if !ok {
			return explicitDate, nil
		}
		rs.stepFacts = append(rs.stepFacts, cf)
		if err := rs.ingestSingleFact(cf.Value(), &explicitDate); err != nil {
			return timeline.Date{}, err
		}
	}
}

func (rs *runState) ingestSingleFact(f timeline.Fact, explicitDate *timeline.Date) error {
	switch f.Kind {
	case timeline.FactBar:
		bar, ok := f.Payload.(pit.MarketBar)
		if !ok {
			return nil
		}
		rs.stepBars = append(rs.stepBars, bar)
		rs.latestBars[bar.Symbol] = bar
		if bar.IsDelisted {
			rs.delistedSyms[bar.Symbol] = true
		}
		if bar.Date.After(*explicitDate) {
			*explicitDate = bar.Date
		}
	case timeline.FactDisclosure:
		if disc, ok := f.Payload.(pit.DisclosureRecord); ok {
			return rs.discIdx.Add(disc)
		}
	case timeline.FactCorpAction:
		act, ok := f.Payload.(ledger.CorpAction)
		if !ok {
			return nil
		}
		rs.stepActions = append(rs.stepActions, act)
		if act.Date.After(*explicitDate) {
			*explicitDate = act.Date
		}
	case timeline.FactFundamental:
		return rs.ingestFundamentalFact(f)
	case timeline.FactSeries:
		return rs.ingestSeriesFact(f)
	case timeline.FactTradeTick, timeline.FactQuoteL1, timeline.FactOrderBookL2:
		return rs.ingestBookFact(f, explicitDate)
	}
	return nil
}

func (rs *runState) ingestFundamentalFact(f timeline.Fact) error {
	rec, ok := f.Payload.(pit.FundamentalRecord)
	if !ok {
		return fmt.Errorf("%w: FactFundamental got %T", ErrInvalidFactPayload, f.Payload)
	}
	if f.Symbol == "" || rec.Symbol != f.Symbol || rec.AvailableTs != f.TS.Available {
		return fmt.Errorf("%w: FactFundamental metadata mismatch for %s", ErrInvalidFactPayload, f.Symbol)
	}
	return rs.fundIdx.Add(rec)
}

func (rs *runState) ingestSeriesFact(f timeline.Fact) error {
	rec, ok := f.Payload.(pit.SeriesRecord)
	if !ok {
		return fmt.Errorf("%w: FactSeries got %T", ErrInvalidFactPayload, f.Payload)
	}
	if rec.Symbol != f.Symbol || rec.AvailableTs != f.TS.Available {
		return fmt.Errorf("%w: FactSeries metadata mismatch for %s", ErrInvalidFactPayload, f.Symbol)
	}
	return rs.seriesIdx.Add(rec)
}

func (rs *runState) computeDates(dt timeline.DecisionTime, explicitDate timeline.Date) (ctxDate, acctDate timeline.Date) {
	ctxDate = explicitDate
	if ctxDate.IsZero() {
		ctxDate = timeline.DateFromKSTMicros(dt.Micros())
	}
	acctDate = rs.prevAcctDate
	if !explicitDate.IsZero() {
		if acctDate.IsZero() || explicitDate.After(acctDate) {
			acctDate = explicitDate
		}
		return ctxDate, acctDate
	}
	kstDay := timeline.DateFromKSTMicros(dt.Micros())
	candAcct := kstDay
	if dt.Micros() < kstDay.KSTMarketOpenMicros() {
		candAcct = kstDay.AddDays(-1)
	}
	if acctDate.IsZero() {
		if !rs.cfg.HoldoutStart.IsZero() && rs.cfg.allowHoldout && candAcct.Before(rs.cfg.HoldoutStart) {
			candAcct = rs.cfg.HoldoutStart
		}
		acctDate = candAcct
	} else if candAcct.After(acctDate) {
		acctDate = candAcct
	}
	return ctxDate, acctDate
}

func (rs *runState) accrueAndSettle(acctDate timeline.Date) error {
	if !rs.prevAcctDate.IsZero() && acctDate.After(rs.prevAcctDate) {
		days := acctDate.DaysSince(rs.prevAcctDate)
		if err := rs.led.AccrueIdleCashInterestWithMarks(rs.res.Marks, rs.cfg.IdleCashRateBps, days); err != nil {
			return err
		}
		if err := rs.led.AccrueShortBorrowFees(rs.res.Marks, days); err != nil {
			return err
		}
	}
	return rs.led.SettlePending(acctDate)
}

func (rs *runState) invokeStrategy(dt timeline.DecisionTime, ctxDate timeline.Date) error {
	clear(rs.pendingBySym)
	for _, po := range rs.queued {
		rs.pendingBySym[po.req.Symbol]++
	}
	rs.decision, rs.date = dt, ctxDate
	ctx := CausalContext{state: &rs.visibleState}
	orders, err := invokeOnDecision(rs.strat, &ctx)
	if err != nil {
		return fmt.Errorf("strategy %s at %d: %w", rs.strat.Name(), dt.Micros(), err)
	}
	if len(orders) == 0 {
		return nil
	}
	canonical := sortOrdersCanonical(orders)
	rs.res.Decisions = append(withRoom(rs, rs.res.Decisions), DecisionRecord{
		DecisionTime: dt,
		Orders:       canonical,
	})
	vc := orderValidationCtx{
		seenIDs:      rs.seenOrderIDs,
		delistedSyms: rs.delistedSyms,
		latestBars:   rs.latestBars,
		books:        rs.books,
		allowShort:   rs.cfg.AllowShort,
	}
	for _, ord := range canonical {
		if err := rs.checkSubmittedOrderMarkets(ord); err != nil {
			return err
		}
		if reason := validateOrderSubmission(ord, vc); reason != "" {
			rs.rejectOrder(dt, ctxDate, ord, reason)
			continue
		}
		rs.queued = append(rs.queued, pendingOrder{
			req:                ord,
			submittedAt:        dt,
			submittedDate:      ctxDate,
			barsRemaining:      rs.cfg.FillDelayBars,
			lastCheckedBarDate: ctxDate,
		})
	}
	return nil
}

func (rs *runState) recordEquity(dt timeline.DecisionTime, ctxDate, acctDate timeline.Date) error {
	if err := rs.conservation.Verify(rs.led, rs.res.Marks); err != nil {
		rs.res.ConservationErr = err
		return err
	}
	eq, err := rs.led.Equity(rs.res.Marks)
	if err != nil {
		return err
	}
	pend, err := rs.led.PendingCash()
	if err != nil {
		return err
	}
	rs.res.EquityCurve = append(rs.res.EquityCurve, EquityPoint{
		Date:         acctDate,
		DecisionTime: dt,
		Equity:       eq,
		Cash:         rs.led.Cash,
		PendingCash:  pend,
	})
	rs.prevAcctDate = acctDate
	rs.lastCtxDate = ctxDate
	return nil
}
