package sim

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"

	"parangsae/internal/broker/kis"
	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

var errNoSessionRow = errors.New("sim: no verified daily row for the session yet")

type heldSpan struct {
	symbol  string
	market  instrument.Market
	since   timeline.Date
	through timeline.Date
}

func (s accountState) heldSymbols() []string {
	symbols := make([]string, 0, len(s.Holdings))
	for symbol := range s.Holdings {
		symbols = append(symbols, symbol)
	}
	sort.Strings(symbols)
	return symbols
}

func (s accountState) lastFillSession(symbol string) timeline.Date {
	var last timeline.Date
	for _, o := range s.Orders {
		if o.Symbol == symbol && o.Fill.QtyTicks > 0 && o.Session.After(last) {
			last = o.Session
		}
	}
	return last
}

func latestFinalSession(now timeline.UtcMicros) timeline.Date {
	day := timeline.DateFromKSTMicros(now)
	if instrument.IsKRXTradingDay(day) && now >= rowFinalAt(day) {
		return day
	}
	return instrument.AddKRXTradingDays(day, -1)
}

func (b *Broker) VerifyHoldings(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.reloadIfStale(); err != nil {
		return err
	}
	return b.verifyHoldings(ctx, b.nowMicros())
}

func (b *Broker) verifyHoldings(ctx context.Context, now timeline.UtcMicros) error {
	final := latestFinalSession(now)
	if b.verifiedThrough == final {
		return nil
	}
	next := b.state.clone()
	for _, symbol := range next.heldSymbols() {
		h := next.Holdings[symbol]
		if err := b.verifyHolding(ctx, heldSpan{symbol: symbol, market: h.Market, since: h.HeldSince, through: final}, now); err != nil {
			return err
		}
		if h.QtyTicks == 0 && !next.lastFillSession(symbol).After(final) {
			delete(next.Holdings, symbol)
		}
	}
	if len(next.Holdings) != len(b.state.Holdings) {
		if err := b.commit(next); err != nil {
			return err
		}
	}
	b.verifiedThrough = final
	return nil
}

func (b *Broker) verifyHolding(ctx context.Context, span heldSpan, now timeline.UtcMicros) error {
	if !span.through.After(span.since) {
		return nil
	}
	rows, err := b.fetchSpan(ctx, span)
	if err != nil {
		return err
	}
	_, err = span.verifiedRow(rows)
	if errors.Is(err, errNoSessionRow) && now >= nextOpeningCall(span.through) {
		return nil
	}
	return err
}

func (b *Broker) fetchSpan(ctx context.Context, span heldSpan) ([]kis.DualDailyBar, error) {
	rows, err := b.cfg.Quotes.FetchDailyDualOHLCV(ctx, kis.DualOHLCVRequest{Symbol: span.symbol, Market: span.market, FromDate: span.since, ToDate: span.through})
	if err != nil {
		return nil, fmt.Errorf("daily rows of %s %s..%s: %w", span.symbol, span.since.ISO(), span.through.ISO(), err)
	}
	slices.SortFunc(rows, func(x, y kis.DualDailyBar) int { return x.Bar.Date.Compare(y.Bar.Date) })
	return rows, nil
}

func (span heldSpan) verifiedRow(rows []kis.DualDailyBar) (kis.DualDailyBar, error) {
	var priced []kis.DualDailyBar
	var last kis.DualDailyBar
	for _, row := range rows {
		if row.Bar.Date.Before(span.since) || row.Bar.Date.After(span.through) {
			continue
		}
		last = row
		if row.HasAdjFactor() {
			priced = append(priced, row)
		} else if !row.Bar.Volume.IsZero() {
			return kis.DualDailyBar{}, span.unadjusted(row.Bar.Date)
		}
	}
	if err := span.requireFlatFactor(priced); err != nil {
		return kis.DualDailyBar{}, err
	}
	if last.Bar.Date != span.through {
		return kis.DualDailyBar{}, fmt.Errorf("%w: %s %s", errNoSessionRow, span.symbol, span.through.ISO())
	}
	return last, nil
}

func (span heldSpan) unadjusted(day timeline.Date) error {
	kind := ErrMarketData
	if day == span.through {
		kind = errNoSessionRow
	}
	return fmt.Errorf("%w: %s %s traded but has no adjusted close", kind, span.symbol, day.ISO())
}

func (span heldSpan) requireFlatFactor(priced []kis.DualDailyBar) error {
	if span.through.After(span.since) && (len(priced) == 0 || priced[0].Bar.Date != span.since) {
		return fmt.Errorf("%w: %s has no adjusted row for %s, the session it was bought in", ErrMarketData, span.symbol, span.since.ISO())
	}
	for i := 1; i < len(priced); i++ {
		if kis.ClassifyAdjFactorStep(priced[i-1], priced[i]) != kis.AdjFactorFlat {
			return fmt.Errorf("%w: %s adjustment factor moved between %s and %s", ErrCorporateAction, span.symbol, priced[i-1].Bar.Date.ISO(), priced[i].Bar.Date.ISO())
		}
	}
	return nil
}
