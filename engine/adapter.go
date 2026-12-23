package engine

import (
	"fmt"

	intengine "github.com/KimSeogyu/parangsae/internal/engine"
	intexecution "github.com/KimSeogyu/parangsae/internal/execution"
	intpit "github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

type strategyAdapter struct {
	strat strategy.Strategy
}

// ToEngineStrategy adapts a public strategy.Strategy into an internal engine.Strategy.
func ToEngineStrategy(s strategy.Strategy) intengine.Strategy {
	if s == nil {
		return nil
	}
	return strategyAdapter{strat: s}
}

func (a strategyAdapter) Format(f fmt.State, verb rune) {
	_, _ = fmt.Fprintf(f, fmt.FormatString(f, verb), a.strat)
}

func (a strategyAdapter) Name() string {
	return a.strat.Name()
}

func (a strategyAdapter) OnDecision(ctx *intengine.CausalContext) ([]intexecution.OrderRequest, error) {
	pubCtx := strategy.NewContext(strategy.ContextBindings{
		Date:            ctx.Date,
		DecisionTime:    ctx.DecisionTime,
		Cash:            ctx.Cash,
		Equity:          ctx.Equity,
		PositionQty:     ctx.PositionQty,
		HeldSymbols:     ctx.HeldSymbols,
		Mark:            ctx.Mark,
		LatestBar:       ctx.LatestBar,
		LatestTradeTick: ctx.LatestTradeTick,
		LatestQuoteL1:   ctx.LatestQuoteL1,
		OrderBook:       ctx.OrderBook,
		StepBars:        func() []intpit.MarketBar { return stepBarsOf(ctx) },
		HasPendingOrder: ctx.HasPendingOrder,
		LatestSeries:    ctx.LatestSeries,
	})
	orders, err := a.strat.OnBar(pubCtx)
	if err != nil {
		return nil, err
	}
	if len(orders) == 0 {
		return nil, nil
	}
	out := make([]intexecution.OrderRequest, len(orders))
	dt := ctx.DecisionTime()
	date := ctx.Date()
	for i, ord := range orders {
		out[i] = convertOrderRequest(ord, dt, date, i)
	}
	return out, nil
}

func convertOrderRequest(ord strategy.Order, dt timeline.DecisionTime, date timeline.Date, idx int) intexecution.OrderRequest {
	cid := ord.ClientOrderID
	if cid == "" {
		cid = fmt.Sprintf("sdk-%d-%d-%s", dt.Micros(), idx, ord.Symbol)
	}
	return intexecution.OrderRequest{
		ClientOrderID: cid,
		Symbol:        ord.Symbol,
		Market:        ord.Market,
		Side:          ord.Side,
		Type:          ord.Type,
		TIF:           ord.TIF,
		Qty:           ord.Qty,
		LimitPrice:    ord.LimitPrice,
		StopPrice:     ord.StopPrice,
		DecisionTime:  dt,
		Date:          date,
		ReduceOnly:    ord.ReduceOnly,
	}
}

func stepBarsOf(ctx *intengine.CausalContext) []intpit.MarketBar {
	var bars []intpit.MarketBar
	for cf := range ctx.StepFacts() {
		f := cf.Value()
		if f.Kind != timeline.FactBar {
			continue
		}
		switch p := f.Payload.(type) {
		case intpit.MarketBar:
			bars = append(bars, p)
		case *intpit.MarketBar:
			if p != nil {
				bars = append(bars, *p)
			}
		}
	}
	return bars
}
