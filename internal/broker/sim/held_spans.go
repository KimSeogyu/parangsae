package sim

import (
	"cmp"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	lateFactorWatchSessions = 20
	lateFactorWatchMinDays  = lateFactorWatchSessions / 5 * 7
)

type sessionClose struct {
	symbol    string
	market    instrument.Market
	session   timeline.Date
	heldTicks int64
}

func (o order) heldChangeTicks() int64 {
	if o.Side == ledger.SideSell {
		return -o.Fill.QtyTicks
	}
	return o.Fill.QtyTicks
}

func (s accountState) sessionCloses() []sessionClose {
	orders := slices.Clone(s.Orders)
	slices.SortStableFunc(orders, func(x, y order) int {
		return cmp.Or(strings.Compare(x.Symbol, y.Symbol), x.Session.Compare(y.Session))
	})
	var closes []sessionClose
	for _, o := range orders {
		next := sessionClose{symbol: o.Symbol, market: o.Market, session: o.Session, heldTicks: o.heldChangeTicks()}
		if last := len(closes) - 1; last >= 0 && closes[last].symbol == o.Symbol {
			next.heldTicks += closes[last].heldTicks
			if closes[last].session == o.Session {
				closes = closes[:last]
			}
		}
		closes = append(closes, next)
	}
	return closes
}

type heldSpan struct {
	Symbol  string            `json:"symbol"`
	Market  instrument.Market `json:"market"`
	Since   timeline.Date     `json:"since"`
	Through timeline.Date     `json:"through"`
}

func (span heldSpan) isHeld() bool { return span.Through.IsZero() }

func (span heldSpan) heldOvernight() bool { return span.Through.After(span.Since) }

func (span heldSpan) watchedThrough() timeline.Date {
	if span.Market != instrument.MarketKRXETF {
		return span.Through
	}
	return instrument.AddKRXTradingDays(span.Through, lateFactorWatchSessions)
}

func (span heldSpan) earliestRelease() timeline.Date {
	if span.Market != instrument.MarketKRXETF {
		return span.Through
	}
	return span.Through.AddDays(lateFactorWatchMinDays)
}

func (s accountState) heldSpans() []heldSpan {
	var spans []heldSpan
	for _, c := range s.sessionCloses() {
		last := len(spans) - 1
		wasHeld := last >= 0 && spans[last].Symbol == c.symbol && spans[last].isHeld()
		switch {
		case c.heldTicks > 0 && !wasHeld:
			spans = append(spans, heldSpan{Symbol: c.symbol, Market: c.market, Since: c.session})
		case c.heldTicks == 0 && wasHeld:
			spans[last].Through = c.session
		}
	}
	return spans
}

func (s accountState) knownThrough(span heldSpan, final timeline.Date) timeline.Date {
	through := final
	if !span.isHeld() && span.Through.Before(final) {
		through = span.Through
	}
	for _, o := range s.Orders {
		if o.isOpen() && o.Side == ledger.SideSell && o.Symbol == span.Symbol && o.Session.Before(through) {
			through = o.Session
		}
	}
	return through
}

func (s accountState) isSettled(sold heldSpan) bool {
	return !slices.ContainsFunc(s.Orders, func(o order) bool {
		return o.isOpen() && o.Symbol == sold.Symbol && !o.Session.After(sold.Through)
	})
}
