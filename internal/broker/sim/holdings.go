package sim

import (
	"context"
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func latestFinalSession(now timeline.UtcMicros) timeline.Date {
	day := timeline.DateFromKSTMicros(now)
	if instrument.IsKRXTradingDay(day) && now >= rowFinalAt(day) {
		return day
	}
	return instrument.AddKRXTradingDays(day, -1)
}

type holdingsReview struct {
	now      timeline.UtcMicros
	final    timeline.Date
	due      []Distribution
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
	review := holdingsReview{now: now, final: latestFinalSession(now)}
	for _, span := range b.state.heldSpans() {
		if slices.Contains(b.state.ReleasedSales, span) {
			continue
		}
		known := span
		known.Through = b.state.knownThrough(span, review.final)
		verified, err := b.reviewSpan(ctx, known, &review)
		if err != nil {
			return holdingsReview{}, err
		}
		if verified && known == span && b.state.isSettled(span) && !review.final.Before(span.watchedThrough()) {
			review.released = append(review.released, span)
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
		next.ReleasedSales = append(next.ReleasedSales, review.released...)
		if err := next.credit(review.due, review.now); err != nil {
			return fmt.Errorf("%w: %w", ErrMarketData, err)
		}
		if err := b.commit(next); err != nil {
			return err
		}
	}
	b.logDistributions(review.due, review.final)
	for _, sold := range review.released {
		if sold.Market != instrument.MarketKRXETF {
			continue
		}
		b.cfg.Logger.Info("simulated sale is no longer watched; a distribution that KIS dates into this holding from now on is not booked", "symbol", sold.Symbol, "held_since", sold.Since.ISO(), "sold_on", sold.Through.ISO())
	}
	b.verifiedThrough = review.final
	return nil
}
