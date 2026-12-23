package sim

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const maxShareRatioDenominator int64 = 20

var errNoSessionRow = errors.New("sim: no verified daily row for the session yet")

type CorporateActions func(symbol string, market instrument.Market, rows []kis.DualDailyBar) ([]ledger.CorpAction, error)

type spanReading struct {
	rows          []kis.DualDailyBar
	distributions []ledger.CorpAction
	gap           error
}

func (r spanReading) covers(exDate timeline.Date) bool {
	return len(r.rows) > 0 && exDate.After(r.rows[0].Bar.Date) && !exDate.After(r.rows[len(r.rows)-1].Bar.Date)
}

func (r spanReading) shownOn(exDate timeline.Date) string {
	for _, act := range r.distributions {
		if act.Date == exDate {
			return fmt.Sprintf("a distribution of %s KRW", fixed.FormatDecimal(act.CashPerShare.Ticks()))
		}
	}
	return "no distribution"
}

func (r spanReading) sessionRow() (kis.DualDailyBar, error) {
	if r.gap != nil {
		return kis.DualDailyBar{}, r.gap
	}
	return r.rows[len(r.rows)-1], nil
}

func (b *Broker) readSpan(ctx context.Context, span heldSpan) (spanReading, error) {
	fetched, err := b.cfg.Quotes.FetchDailyDualOHLCV(ctx, kis.DualOHLCVRequest{Symbol: span.Symbol, Market: span.Market, FromDate: span.Since, ToDate: span.Through})
	if err != nil {
		return spanReading{}, fmt.Errorf("daily rows of %s %s..%s: %w", span.Symbol, span.Since.ISO(), span.Through.ISO(), err)
	}
	slices.SortFunc(fetched, func(x, y kis.DualDailyBar) int { return x.Bar.Date.Compare(y.Bar.Date) })
	reading, err := span.readRows(fetched)
	if err != nil || len(reading.rows) == 0 {
		return reading, err
	}
	if span.Market != instrument.MarketKRXETF {
		return reading, span.requireFlatFactor(reading.rows)
	}
	reading.distributions, err = b.distributionsIn(span, reading.rows)
	return reading, err
}

func (span heldSpan) readRows(fetched []kis.DualDailyBar) (spanReading, error) {
	reading := spanReading{gap: fmt.Errorf("%w: %s %s", errNoSessionRow, span.Symbol, span.Through.ISO())}
	for _, row := range fetched {
		if row.Bar.Date.Before(span.Since) || row.Bar.Date.After(span.Through) {
			continue
		}
		if !row.HasAdjFactor() && !row.Bar.Volume.IsZero() {
			unadjusted := fmt.Sprintf("%s %s traded but has no adjusted close", span.Symbol, row.Bar.Date.ISO())
			if row.Bar.Date != span.Through {
				return spanReading{}, fmt.Errorf("%w: %s", ErrMarketData, unadjusted)
			}
			reading.gap = fmt.Errorf("%w: %s", errNoSessionRow, unadjusted)
			break
		}
		reading.rows = append(reading.rows, row)
		if row.Bar.Date == span.Through {
			reading.gap = nil
		}
	}
	if span.heldOvernight() && (len(reading.rows) == 0 || reading.rows[0].Bar.Date != span.Since || !reading.rows[0].HasAdjFactor()) {
		return spanReading{}, fmt.Errorf("%w: %s has no adjusted row for %s, the session it was bought in", ErrMarketData, span.Symbol, span.Since.ISO())
	}
	return reading, nil
}

func (span heldSpan) requireFlatFactor(rows []kis.DualDailyBar) error {
	priced := slices.DeleteFunc(slices.Clone(rows), func(row kis.DualDailyBar) bool { return !row.HasAdjFactor() })
	for i := 1; i < len(priced); i++ {
		if kis.ClassifyAdjFactorStep(priced[i-1], priced[i]) != kis.AdjFactorFlat {
			return fmt.Errorf("%w: %s adjustment factor moved between %s and %s", ErrCorporateAction, span.Symbol, priced[i-1].Bar.Date.ISO(), priced[i].Bar.Date.ISO())
		}
	}
	return nil
}

func (b *Broker) distributionsIn(span heldSpan, rows []kis.DualDailyBar) ([]ledger.CorpAction, error) {
	actions, err := b.cfg.CorporateActions(span.Symbol, span.Market, rows)
	if err != nil {
		return nil, err
	}
	for _, act := range actions {
		if act.Kind != ledger.CorpCashDividend {
			return nil, fmt.Errorf("%w: %s changed its share count on %s", ErrCorporateAction, span.Symbol, act.Date.ISO())
		}
		if b.state.isBooked(span.Symbol, act.Date) {
			continue
		}
		if err := requireCashStep(act, rows); err != nil {
			return nil, err
		}
	}
	return actions, nil
}

func rowsAcross(symbol string, exDate timeline.Date, rows []kis.DualDailyBar) (prev, cur kis.DualDailyBar, err error) {
	i := slices.IndexFunc(rows, func(row kis.DualDailyBar) bool { return row.Bar.Date == exDate })
	if i < 1 || rows[i-1].Bar.Date != instrument.AddKRXTradingDays(exDate, -1) {
		return prev, cur, fmt.Errorf("%w: %s has a distribution by %s but KIS sent no row for that session or the one before it, so its ex-date and amount are unknown", ErrMarketData, symbol, exDate.ISO())
	}
	return rows[i-1], rows[i], nil
}

func requireCashStep(act ledger.CorpAction, rows []kis.DualDailyBar) error {
	prev, cur, err := rowsAcross(act.Symbol, act.Date, rows)
	if err != nil {
		return err
	}
	if num, den, fits := fittingShareRatio(prev, cur); fits {
		return fmt.Errorf("%w: %s adjustment factor step on %s fits a distribution of %s KRW and also a %d-for-%d split", ErrCorporateAction, act.Symbol, act.Date.ISO(), fixed.FormatDecimal(act.CashPerShare.Ticks()), num, den)
	}
	return nil
}

func fittingShareRatio(prev, cur kis.DualDailyBar) (int64, int64, bool) {
	before := new(big.Int).Mul(big.NewInt(prev.AdjClose.Ticks()), big.NewInt(cur.Bar.RawClose.Ticks()))
	after := new(big.Int).Mul(big.NewInt(cur.AdjClose.Ticks()), big.NewInt(prev.Bar.RawClose.Ticks()))
	beforeSlack := new(big.Int).Mul(big.NewInt(fixed.Scale), big.NewInt(cur.Bar.RawClose.Ticks()))
	afterSlack := new(big.Int).Mul(big.NewInt(fixed.Scale), big.NewInt(prev.Bar.RawClose.Ticks()))
	scaledSum := func(x *big.Int, xTimes int64, y *big.Int, yTimes int64) *big.Int {
		return new(big.Int).Add(new(big.Int).Mul(x, big.NewInt(xTimes)), new(big.Int).Mul(y, big.NewInt(yTimes)))
	}
	for den := int64(1); den <= maxShareRatioDenominator; den++ {
		for num := den + 1; num <= 2*den; num++ {
			if scaledSum(after, den, before, -num).CmpAbs(scaledSum(afterSlack, den, beforeSlack, num)) <= 0 {
				return num, den, true
			}
		}
	}
	return 0, 0, false
}
