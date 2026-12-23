package sim

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const DistributionProvenance = "derived"

var ErrDistributionDue = errors.New("sim: a distribution of a held ETF is due and not booked yet; it is booked by VerifyHoldings only, so that the live ledger can follow before cash is compared or spent")

type Distribution struct {
	Symbol            string        `json:"symbol"`
	ExDate            timeline.Date `json:"ex_date"`
	CashPerShareTicks int64         `json:"cash_per_share_ticks"`
	QtyTicks          int64         `json:"qty_ticks"`
	CashTicks         int64         `json:"cash_ticks"`
	Provenance        string        `json:"provenance"`
}

type bookedDistribution struct {
	Distribution
	BookedAtUs timeline.UtcMicros `json:"booked_at_us"`
}

func distributionCashTicks(cashPerShareTicks, qtyTicks int64) (int64, error) {
	cashPerShare, err := fixed.NewPrice(cashPerShareTicks)
	if err != nil {
		return 0, err
	}
	qty, err := fixed.NewQty(qtyTicks)
	if err != nil {
		return 0, err
	}
	cash, err := fixed.CalcNotionalFloor(cashPerShare, qty)
	return cash.Ticks(), err
}

func newDistribution(act ledger.CorpAction, qtyTicks int64) (Distribution, error) {
	cash, err := distributionCashTicks(act.CashPerShare.Ticks(), qtyTicks)
	if err != nil {
		return Distribution{}, err
	}
	d := Distribution{
		Symbol: act.Symbol, ExDate: act.Date, CashPerShareTicks: act.CashPerShare.Ticks(), QtyTicks: qtyTicks, CashTicks: cash, Provenance: DistributionProvenance,
	}
	return d, d.Verify()
}

func (d Distribution) Verify() error {
	if d.Symbol == "" || !instrument.IsKRXTradingDay(d.ExDate) || d.Provenance != DistributionProvenance {
		return fmt.Errorf("distribution of %q on %s has no usable identity", d.Symbol, d.ExDate.ISO())
	}
	if d.CashPerShareTicks <= 0 || d.CashPerShareTicks%fixed.Scale != 0 || d.QtyTicks <= 0 || d.QtyTicks%fixed.Scale != 0 {
		return fmt.Errorf("distribution of %s on %s has an unusable amount or share count", d.Symbol, d.ExDate.ISO())
	}
	if want, err := distributionCashTicks(d.CashPerShareTicks, d.QtyTicks); err != nil || want != d.CashTicks {
		return fmt.Errorf("distribution of %s on %s does not equal its amount per share times its shares", d.Symbol, d.ExDate.ISO())
	}
	return nil
}

func CompareDistributions(x, y Distribution) int {
	return cmp.Or(x.ExDate.Compare(y.ExDate), strings.Compare(x.Symbol, y.Symbol))
}

func (s accountState) entitledTicks(symbol string, exDate timeline.Date) (int64, bool) {
	var qtyTicks int64
	for _, o := range s.Orders {
		if o.Symbol != symbol || o.Market != instrument.MarketKRXETF || !o.Session.Before(exDate) {
			continue
		}
		if o.isOpen() {
			return 0, false
		}
		if o.Side == ledger.SideBuy {
			qtyTicks += o.Fill.QtyTicks
		} else {
			qtyTicks -= o.Fill.QtyTicks
		}
	}
	return qtyTicks, true
}

func (s accountState) isBooked(symbol string, exDate timeline.Date) bool {
	return slices.ContainsFunc(s.Distributions, func(d bookedDistribution) bool { return d.Symbol == symbol && d.ExDate == exDate })
}

func (s accountState) requireBookedStillShown(symbol string, reading spanReading) error {
	for _, d := range s.Distributions {
		if d.Symbol != symbol || !reading.covers(d.ExDate) {
			continue
		}
		prev, cur, err := rowsAcross(symbol, d.ExDate, reading.rows)
		if err != nil {
			return err
		}
		if !d.fits(prev, cur) {
			return fmt.Errorf("%w: KIS shows %s of %s on %s, but %s KRW per share is booked; the simulation goes on only when KIS shows the booked amount again, else start a new simulated account",
				ErrMarketData, reading.shownOn(d.ExDate), symbol, d.ExDate.ISO(), fixed.FormatDecimal(d.CashPerShareTicks))
		}
	}
	return nil
}

func (d Distribution) fits(prev, cur kis.DualDailyBar) bool {
	return stepBeyond(d.CashPerShareTicks+fixed.Scale/2, prev, cur) != kis.AdjFactorUp &&
		stepBeyond(d.CashPerShareTicks-fixed.Scale/2, prev, cur) != kis.AdjFactorDown
}

func stepBeyond(cashPerShareTicks int64, prev, cur kis.DualDailyBar) kis.AdjFactorStep {
	exPrice, err := fixed.NewPrice(prev.Bar.RawClose.Ticks() - cashPerShareTicks)
	if err != nil {
		return kis.AdjFactorDown
	}
	prev.Bar.RawClose = exPrice
	return kis.ClassifyAdjFactorStep(prev, cur)
}

func (s accountState) dueDistributions(symbol string, reading spanReading) ([]Distribution, bool, error) {
	if err := s.requireBookedStillShown(symbol, reading); err != nil {
		return nil, false, err
	}
	var due []Distribution
	waiting := false
	for _, act := range reading.distributions {
		if s.isBooked(symbol, act.Date) {
			continue
		}
		qtyTicks, settled := s.entitledTicks(symbol, act.Date)
		if !settled {
			waiting = true
			continue
		}
		d, err := newDistribution(act, qtyTicks)
		if err != nil {
			return nil, false, fmt.Errorf("%w: %w", ErrMarketData, err)
		}
		due = append(due, d)
	}
	return due, waiting, nil
}

func (s *accountState) credit(due []Distribution, at timeline.UtcMicros) error {
	for _, d := range due {
		cash, err := fixed.CheckedAdd(s.CashTicks, d.CashTicks)
		if err != nil {
			return err
		}
		s.CashTicks = cash
		s.Distributions = append(s.Distributions, bookedDistribution{Distribution: d, BookedAtUs: at})
	}
	return nil
}

func (s accountState) verifyDistributions() (int64, error) {
	var total int64
	exDates := make(map[string]map[timeline.Date]bool)
	for _, d := range s.Distributions {
		if err := d.Verify(); err != nil {
			return 0, err
		}
		if d.BookedAtUs < rowFinalAt(d.ExDate) {
			return 0, fmt.Errorf("distribution of %s on %s was booked before its row was final", d.Symbol, d.ExDate.ISO())
		}
		if exDates[d.Symbol] == nil {
			exDates[d.Symbol] = make(map[timeline.Date]bool)
		}
		if exDates[d.Symbol][d.ExDate] {
			return 0, fmt.Errorf("distribution of %s on %s appears twice", d.Symbol, d.ExDate.ISO())
		}
		exDates[d.Symbol][d.ExDate] = true
		if entitled, settled := s.entitledTicks(d.Symbol, d.ExDate); !settled || entitled != d.QtyTicks {
			return 0, fmt.Errorf("distribution of %s on %s is for %d ticks but the fills before that day add up to %d", d.Symbol, d.ExDate.ISO(), d.QtyTicks, entitled)
		}
		var err error
		if total, err = fixed.CheckedAdd(total, d.CashTicks); err != nil {
			return 0, err
		}
	}
	return total, nil
}

func (b *Broker) logDistributions(due []Distribution, final timeline.Date) {
	for _, d := range due {
		attrs := []any{
			"symbol", d.Symbol, "ex_date", d.ExDate.ISO(), "cash_per_share", fixed.FormatDecimal(d.CashPerShareTicks),
			"qty_whole", d.QtyTicks / fixed.Scale, "cash", fixed.FormatDecimal(d.CashTicks), "provenance", d.Provenance,
		}
		if d.ExDate == final {
			b.cfg.Logger.Info("simulated distribution booked", attrs...)
			continue
		}
		b.cfg.Logger.Warn("simulated distribution booked after its ex-date session", append(attrs, "seen_in_rows_through", final.ISO())...)
	}
}
