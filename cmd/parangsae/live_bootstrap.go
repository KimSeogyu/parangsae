package main

import (
	"context"
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type bootstrapPosReq struct {
	sym   string
	qty   fixed.Qty
	today timeline.Date
}

func fetchBootstrapPosition(ctx context.Context, quotes liveQuoteProvider, req bootstrapPosReq) (*ledger.Position, int64, error) {
	var px fixed.Price
	var basisTicks int64
	if quotes != nil {
		fetched, err := quotes.FetchCurrentPrice(ctx, req.sym)
		if err != nil {
			return nil, 0, fmt.Errorf("fetch bootstrap price for %s: %w", req.sym, err)
		}
		if fetched.Ticks() > 0 {
			notional, err := fixed.CalcNotional(fetched, req.qty)
			if err != nil {
				return nil, 0, err
			}
			px, basisTicks = fetched, notional.Ticks()
		}
	}
	return &ledger.Position{
		Symbol: req.sym, Qty: req.qty, CostBasisTicks: basisTicks,
		Lots: []ledger.TaxLot{{Qty: req.qty, CostPrice: px, CostBasisTicks: basisTicks, AcquiredDate: req.today}},
	}, basisTicks, nil
}

func bootstrapLedgerFromBroker(ctx context.Context, port execution.ExecutionPort, quotes liveQuoteProvider, todayDate timeline.Date) (*ledger.Ledger, error) {
	acct, err := port.FetchAccountState(ctx)
	if err != nil {
		return nil, err
	}
	if len(acct.OpenOrders) > 0 {
		return nil, fmt.Errorf("broker has %d open order(s); cancel open orders before --bootstrap-from-broker", len(acct.OpenOrders))
	}
	bootCash := acct.Cash
	if acct.HasSettledT2Cash {
		bootCash = acct.SettledT2Cash
	}
	led := ledger.New(bootCash, ledger.AccountingFIFO)
	if len(acct.Positions) == 0 {
		return led, nil
	}
	syms := make([]string, 0, len(acct.Positions))
	for sym, q := range acct.Positions {
		if q.Ticks() > 0 {
			syms = append(syms, sym)
		}
	}
	sort.Strings(syms)
	initTicks := bootCash.Ticks()
	for _, sym := range syms {
		pos, basisTicks, err := fetchBootstrapPosition(ctx, quotes, bootstrapPosReq{sym: sym, qty: acct.Positions[sym], today: todayDate})
		if err != nil {
			return nil, err
		}
		initTicks, err = fixed.CheckedAdd(initTicks, basisTicks)
		if err != nil {
			return nil, err
		}
		led.Positions[sym] = pos
	}
	led.InitialCash = fixed.NewCash(initTicks)
	return led, nil
}
