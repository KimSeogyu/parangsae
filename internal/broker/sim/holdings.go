package sim

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"parangsae/internal/broker/kis"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/timeline"
)

var errNoSessionRow = errors.New("sim: no verified daily row for the session yet")

type heldSpan struct {
	Symbol  string            `json:"symbol"`
	Market  instrument.Market `json:"market"`
	Since   timeline.Date     `json:"since"`
	Through timeline.Date     `json:"through"`
}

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
	for _, span := range b.state.heldSpans(final) {
		if _, err := b.verifySpan(ctx, span, now); err != nil {
			return err
		}
	}
	if err := b.verifySales(ctx, final, now); err != nil {
		return err
	}
	b.verifiedThrough = final
	return nil
}

func (b *Broker) verifySales(ctx context.Context, final timeline.Date, now timeline.UtcMicros) error {
	next := b.state.clone()
	next.UnverifiedSales = []heldSpan{}
	for _, sold := range b.state.UnverifiedSales {
		verified := false
		if !sold.Through.After(final) {
			var err error
			if verified, err = b.verifySpan(ctx, sold, now); err != nil {
				return err
			}
		}
		if !verified {
			next.UnverifiedSales = append(next.UnverifiedSales, sold)
		}
	}
	if len(next.UnverifiedSales) == len(b.state.UnverifiedSales) {
		return nil
	}
	return b.commit(next)
}

func (b *Broker) verifySpan(ctx context.Context, span heldSpan, now timeline.UtcMicros) (bool, error) {
	if !span.Through.After(span.Since) {
		return true, nil
	}
	rows, err := b.fetchSpan(ctx, span)
	if err != nil {
		return false, err
	}
	_, err = span.verifiedRow(rows)
	if errors.Is(err, errNoSessionRow) && now >= nextOpeningCall(span.Through) {
		b.cfg.Logger.Warn("simulated holding is not verified yet; it is checked again after the next session", "symbol", span.Symbol, "session", span.Through.ISO(), "err", err)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if span.Market != instrument.MarketKRXETF {
		b.cfg.Logger.Warn("KIS prices do not show a cash dividend of a stock; one that went ex while this simulated holding was open is missing from the simulated cash", "symbol", span.Symbol, "held_since", span.Since.ISO(), "through", span.Through.ISO())
	}
	return true, nil
}

func (b *Broker) fetchSpan(ctx context.Context, span heldSpan) ([]kis.DualDailyBar, error) {
	rows, err := b.cfg.Quotes.FetchDailyDualOHLCV(ctx, kis.DualOHLCVRequest{Symbol: span.Symbol, Market: span.Market, FromDate: span.Since, ToDate: span.Through})
	if err != nil {
		return nil, fmt.Errorf("daily rows of %s %s..%s: %w", span.Symbol, span.Since.ISO(), span.Through.ISO(), err)
	}
	slices.SortFunc(rows, func(x, y kis.DualDailyBar) int { return x.Bar.Date.Compare(y.Bar.Date) })
	return rows, nil
}

func (span heldSpan) verifiedRow(rows []kis.DualDailyBar) (kis.DualDailyBar, error) {
	var priced []kis.DualDailyBar
	var last kis.DualDailyBar
	for _, row := range rows {
		if row.Bar.Date.Before(span.Since) || row.Bar.Date.After(span.Through) {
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
	if last.Bar.Date != span.Through {
		return kis.DualDailyBar{}, fmt.Errorf("%w: %s %s", errNoSessionRow, span.Symbol, span.Through.ISO())
	}
	return last, nil
}

func (span heldSpan) unadjusted(day timeline.Date) error {
	kind := ErrMarketData
	if day == span.Through {
		kind = errNoSessionRow
	}
	return fmt.Errorf("%w: %s %s traded but has no adjusted close", kind, span.Symbol, day.ISO())
}

func (span heldSpan) requireFlatFactor(priced []kis.DualDailyBar) error {
	if span.Through.After(span.Since) && (len(priced) == 0 || priced[0].Bar.Date != span.Since) {
		return fmt.Errorf("%w: %s has no adjusted row for %s, the session it was bought in", ErrMarketData, span.Symbol, span.Since.ISO())
	}
	for i := 1; i < len(priced); i++ {
		if kis.ClassifyAdjFactorStep(priced[i-1], priced[i]) != kis.AdjFactorFlat {
			return fmt.Errorf("%w: %s adjustment factor moved between %s and %s", ErrCorporateAction, span.Symbol, priced[i-1].Bar.Date.ISO(), priced[i].Bar.Date.ISO())
		}
	}
	return nil
}
