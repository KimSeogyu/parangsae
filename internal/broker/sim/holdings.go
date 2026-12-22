package sim

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/timeline"
)

const lateFactorWatchSessions = 20

func (s accountState) heldSpans(final timeline.Date) []heldSpan {
	spans := make([]heldSpan, 0, len(s.Holdings))
	for symbol, h := range s.Holdings {
		spans = append(spans, heldSpan{Symbol: symbol, Market: h.Market, Since: h.HeldSince, Through: s.surelyHeldThrough(symbol, final)})
	}
	slices.SortFunc(spans, func(x, y heldSpan) int { return strings.Compare(x.Symbol, y.Symbol) })
	return spans
}

func (s accountState) surelyHeldThrough(symbol string, final timeline.Date) timeline.Date {
	through := final
	for _, o := range s.Orders {
		if o.isOpen() && o.Side == ledger.SideSell && o.Symbol == symbol && o.Session.Before(through) {
			through = o.Session
		}
	}
	return through
}

func latestFinalSession(now timeline.UtcMicros) timeline.Date {
	day := timeline.DateFromKSTMicros(now)
	if instrument.IsKRXTradingDay(day) && now >= rowFinalAt(day) {
		return day
	}
	return instrument.AddKRXTradingDays(day, -1)
}

func (span heldSpan) canHavePaid() bool {
	return span.Market == instrument.MarketKRXETF && span.heldOvernight()
}

func (span heldSpan) awaitsLateFactor(final timeline.Date) bool {
	return span.canHavePaid() && final.Before(instrument.AddKRXTradingDays(span.Through, lateFactorWatchSessions))
}

type holdingsReview struct {
	now      timeline.UtcMicros
	final    timeline.Date
	due      []Distribution
	watched  []heldSpan
	released []heldSpan
}

func (b *Broker) VerifyHoldings(ctx context.Context) ([]Distribution, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.reloadIfStale(); err != nil {
		return nil, err
	}
	if now := b.nowMicros(); b.verifiedThrough != latestFinalSession(now) {
		review, err := b.reviewHoldings(ctx, now)
		if err != nil {
			return nil, err
		}
		if err := b.adopt(review); err != nil {
			return nil, err
		}
	}
	booked := make([]Distribution, len(b.state.Distributions))
	for i, d := range b.state.Distributions {
		booked[i] = d.Distribution
	}
	return booked, nil
}

func (b *Broker) requireVerifiedHoldings(ctx context.Context, now timeline.UtcMicros) error {
	if b.verifiedThrough == latestFinalSession(now) {
		return nil
	}
	review, err := b.reviewHoldings(ctx, now)
	if err != nil {
		return err
	}
	if len(review.due) > 0 {
		return ErrDistributionDue
	}
	return b.adopt(review)
}

func (b *Broker) reviewHoldings(ctx context.Context, now timeline.UtcMicros) (holdingsReview, error) {
	review := holdingsReview{now: now, final: latestFinalSession(now), watched: []heldSpan{}}
	for _, span := range b.state.heldSpans(review.final) {
		if _, err := b.reviewSpan(ctx, span, &review); err != nil {
			return holdingsReview{}, err
		}
	}
	for _, sold := range b.state.UnverifiedSales {
		verified := false
		if !sold.Through.After(review.final) {
			var err error
			if verified, err = b.reviewSpan(ctx, sold, &review); err != nil {
				return holdingsReview{}, err
			}
		}
		if verified && !sold.awaitsLateFactor(review.final) {
			review.released = append(review.released, sold)
		} else {
			review.watched = append(review.watched, sold)
		}
	}
	slices.SortFunc(review.due, CompareDistributions)
	return review, nil
}

func (b *Broker) reviewSpan(ctx context.Context, span heldSpan, review *holdingsReview) (bool, error) {
	if !span.heldOvernight() {
		return true, nil
	}
	reading, err := b.readSpan(ctx, span)
	if err != nil {
		return false, err
	}
	if reading.gap != nil && review.now < nextOpeningCall(span.Through) {
		return false, reading.gap
	}
	due, waiting, err := b.state.dueDistributions(span.Symbol, reading)
	if err != nil {
		return false, err
	}
	review.due = append(review.due, due...)
	if waiting {
		b.cfg.Logger.Warn("simulated distribution waits for an order from before its ex-date that is still open", "symbol", span.Symbol)
	}
	if reading.gap != nil {
		b.cfg.Logger.Warn("simulated holding is not verified yet; it is checked again after the next session", "symbol", span.Symbol, "session", span.Through.ISO(), "err", reading.gap)
		return false, nil
	}
	if span.Market != instrument.MarketKRXETF {
		b.cfg.Logger.Warn("KIS prices do not show a cash dividend of a stock; one that went ex while this simulated holding was open is missing from the simulated cash", "symbol", span.Symbol, "held_since", span.Since.ISO(), "through", span.Through.ISO())
	}
	return true, nil
}

func (b *Broker) adopt(review holdingsReview) error {
	if len(review.due) > 0 || len(review.released) > 0 {
		next := b.state.clone()
		next.UnverifiedSales = review.watched
		if err := next.credit(review.due, review.now); err != nil {
			return fmt.Errorf("%w: %w", ErrMarketData, err)
		}
		if err := b.commit(next); err != nil {
			return err
		}
	}
	b.logDistributions(review.due, review.final)
	for _, sold := range slices.DeleteFunc(review.released, func(sold heldSpan) bool { return !sold.canHavePaid() }) {
		b.cfg.Logger.Info("simulated sale is no longer watched; a distribution that KIS dates into this holding from now on is not booked", "symbol", sold.Symbol, "held_since", sold.Since.ISO(), "sold_on", sold.Through.ISO())
	}
	b.verifiedThrough = review.final
	return nil
}
