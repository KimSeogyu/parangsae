package main

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/broker/kis"
	"github.com/KimSeogyu/parangsae/internal/broker/sim"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

type liveHoldingsVerifier interface {
	VerifyHoldings(ctx context.Context) ([]sim.Distribution, error)
}

type liveBookedDistribution struct {
	sim.Distribution
	InOpeningCash bool `json:"in_opening_cash"`
}

func simCorporateActions(symbol string, market instrument.Market, rows []kis.DualDailyBar) ([]ledger.CorpAction, error) {
	_, recs, err := ReconcileSymbolTimeline(reconcileRequest{
		symbol: symbol, market: market, fromDate: rows[0].Bar.Date, toDate: rows[len(rows)-1].Bar.Date, kisDualBars: rows,
	})
	if errors.Is(err, ErrUnmappedKISAdjFactorJump) || errors.Is(err, ErrSurvivorshipGap) {
		return nil, fmt.Errorf("%w: %w", sim.ErrCorporateAction, err)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", sim.ErrMarketData, err)
	}
	actions := make([]ledger.CorpAction, len(recs))
	for i, rec := range recs {
		fact, _, err := checkStreamRecord(rec)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", sim.ErrMarketData, err)
		}
		act, ok := fact.Payload.(ledger.CorpAction)
		if !ok {
			return nil, fmt.Errorf("%w: %s has a %T among its corporate actions", sim.ErrMarketData, symbol, fact.Payload)
		}
		actions[i] = act
	}
	return actions, nil
}

func creditDistribution(led *ledger.Ledger, d sim.Distribution) error {
	cash, err := led.Cash.Add(fixed.NewCash(d.CashTicks))
	if err != nil {
		return err
	}
	earned, err := led.DividendsEarned.Add(fixed.NewCash(d.CashTicks))
	if err != nil {
		return err
	}
	led.Cash, led.DividendsEarned = cash, earned
	return nil
}

func (st *liveRuntimeState) distributionsMissingFrom(account []sim.Distribution) ([]sim.Distribution, error) {
	missing := slices.Clone(account)
	for _, booked := range st.distributions {
		i := slices.Index(missing, booked.Distribution)
		if i < 0 {
			return nil, fmt.Errorf("live: the ledger booked a distribution of %s on %s that the simulated account does not hold in the same amount", booked.Symbol, booked.ExDate.ISO())
		}
		missing = slices.Delete(missing, i, i+1)
	}
	slices.SortFunc(missing, sim.CompareDistributions)
	return missing, nil
}

func (r *liveRunner) bookSimDistributions(ctx context.Context) error {
	if r.holdings == nil {
		return nil
	}
	account, err := r.holdings.VerifyHoldings(ctx)
	if err != nil {
		return err
	}
	missing, err := r.state.distributionsMissingFrom(account)
	if err != nil || len(missing) == 0 {
		return err
	}
	ledBefore, bookedBefore := r.led.Clone(), slices.Clone(r.state.distributions)
	if err := r.creditAndSave(missing); err != nil {
		r.led, r.state.distributions = ledBefore, bookedBefore
		return fmt.Errorf("live: book simulated distributions into the ledger: %w", err)
	}
	for _, d := range missing {
		r.logger.Info("simulated distribution credited to the ledger", "symbol", d.Symbol, "ex_date", d.ExDate.ISO(), "cash_per_share", fixed.FormatDecimal(d.CashPerShareTicks),
			"qty_whole", d.QtyTicks/fixed.Scale, "cash", fixed.FormatDecimal(d.CashTicks), "provenance", d.Provenance)
	}
	return nil
}

func (r *liveRunner) creditAndSave(missing []sim.Distribution) error {
	for _, d := range missing {
		if err := creditDistribution(r.led, d); err != nil {
			return err
		}
		r.state.distributions = append(r.state.distributions, liveBookedDistribution{Distribution: d})
	}
	return saveLiveSnapshot(r.ledgerStatePath, r.led, r.state)
}

func (r *liveRunner) verifySimHoldings(pc *pollCycle) error {
	err := r.bookSimDistributions(pc.ctx)
	if err != nil {
		r.logger.Error("simulated holdings cannot be verified; nothing is decided or sent", "date", pc.todayDate.ISO(), "err", err)
		pc.pollFailed = true
	}
	return err
}

func (s *liveSession) openingDistributions(ctx context.Context) ([]liveBookedDistribution, int) {
	if s.venue.holdings == nil {
		return nil, 0
	}
	account, err := s.venue.holdings.VerifyHoldings(ctx)
	if err != nil {
		s.logger.Error("verify simulated holdings before bootstrap failed", "err", err)
		return nil, 1
	}
	opening := make([]liveBookedDistribution, len(account))
	for i, d := range account {
		opening[i] = liveBookedDistribution{Distribution: d, InOpeningCash: true}
	}
	return opening, 0
}
