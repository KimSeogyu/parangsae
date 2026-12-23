package sim

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const courtParticipationBps int64 = 1_000

func wholeWonCost(notional fixed.Notional, bps fixed.Bps) (int64, error) {
	ticks, err := fixed.MulDivFloor(notional.Ticks(), bps.Int64(), fixed.BpsDenom)
	if err != nil {
		return 0, err
	}
	return ticks - ticks%fixed.Scale, nil
}

func newFill(o order, price fixed.Price, qtyTicks int64, at timeline.UtcMicros) (fill, error) {
	qty, err := fixed.NewQty(qtyTicks)
	if err != nil {
		return fill{}, err
	}
	notional, err := fixed.CalcNotional(price, qty)
	if err != nil {
		return fill{}, err
	}
	sched := instrument.DefaultKRXSchedule(o.Market)
	feeBps, taxBps := sched.BuyFeeBps, fixed.NewBps(0)
	if o.Side == ledger.SideSell {
		feeBps, taxBps = sched.SellFeeBps, sched.SellTaxBpsForMarket(o.Market, instrument.AddKRXTradingDays(o.Session, 2))
	}
	fee, err := wholeWonCost(notional, feeBps)
	if err != nil {
		return fill{}, err
	}
	tax, err := wholeWonCost(notional, taxBps)
	if err != nil {
		return fill{}, err
	}
	return fill{QtyTicks: qtyTicks, PriceTicks: price.Ticks(), NotionalTicks: notional.Ticks(), FeeTicks: fee, TaxTicks: tax, BookedAtUs: at}, nil
}

func participationCapTicks(volume fixed.Qty) (int64, error) {
	capTicks, err := fixed.MulDivFloor(volume.Ticks(), courtParticipationBps, fixed.BpsDenom)
	if err != nil {
		return 0, err
	}
	return capTicks - capTicks%fixed.Scale, nil
}

func buyReserveTicks(o order, remainingTicks int64) (int64, error) {
	ceilingTicks := o.UpperLimitTicks
	if o.isLimit() {
		ceilingTicks = o.LimitPriceTicks
	}
	ceiling, err := fixed.NewPrice(ceilingTicks)
	if err != nil {
		return 0, err
	}
	qty, err := fixed.NewQty(remainingTicks)
	if err != nil {
		return 0, err
	}
	notional, err := fixed.CalcNotionalCeil(ceiling, qty)
	if err != nil {
		return 0, err
	}
	fee, err := notional.FeeCeil(instrument.DefaultKRXSchedule(o.Market).BuyFeeBps)
	if err != nil {
		return 0, err
	}
	return fixed.CheckedAdd(notional.Ticks(), fee.Ticks())
}
