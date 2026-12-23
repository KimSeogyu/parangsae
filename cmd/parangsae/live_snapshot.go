package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const maxLiveSnapshotBytes = 16 << 20

type liveTaxLotSnapshot struct {
	QtyTicks       int64         `json:"qty_ticks"`
	CostPriceTicks int64         `json:"cost_price_ticks"`
	CostBasisTicks int64         `json:"cost_basis_ticks"`
	AcquiredDate   timeline.Date `json:"acquired_date"`
}

type livePositionSnapshot struct {
	Symbol         string               `json:"symbol"`
	QtyTicks       int64                `json:"qty_ticks"`
	Lots           []liveTaxLotSnapshot `json:"lots,omitempty"`
	CostBasisTicks int64                `json:"cost_basis_ticks"`
}

type livePendingSnapshot struct {
	SettleDate  timeline.Date `json:"settle_date"`
	AmountTicks int64         `json:"amount_ticks"`
	Tag         string        `json:"tag,omitempty"`
}

type liveStrategyStateSnapshot struct {
	Strategy          string                        `json:"strategy,omitempty"`
	Venue             string                        `json:"venue,omitempty"`
	CurrentKSTDay     string                        `json:"current_kst_day,omitempty"`
	SeenRcepts        []string                      `json:"seen_rcepts,omitempty"`
	TargetExit        map[string]timeline.Date      `json:"target_exit,omitempty"`
	SymbolMarket      map[string]string             `json:"symbol_market,omitempty"`
	PendingRcept      map[string]string             `json:"pending_rcept,omitempty"`
	EntryAvail        map[string]int64              `json:"entry_avail_us,omitempty"`
	EntryEndDate      map[string]timeline.Date      `json:"entry_end_date,omitempty"`
	CancelledAvail    map[string]int64              `json:"cancelled_avail_us,omitempty"`
	CancelledRcept    map[string]string             `json:"cancelled_rcept,omitempty"`
	ActiveOfferRcepts map[string][]string           `json:"active_offer_rcepts,omitempty"`
	FilledRcepts      []string                      `json:"filled_rcepts,omitempty"`
	ExitEpoch         map[string]int                `json:"exit_epoch,omitempty"`
	ListWatermark     string                        `json:"list_watermark,omitempty"`
	Filings           map[string]liveFilingSnapshot `json:"filings,omitempty"`
	Adapter           *liveAdapterSnapshot          `json:"adapter,omitempty"`
}

type liveLedgerSnapshot struct {
	InitialCashTicks     int64                              `json:"initial_cash_ticks"`
	CashTicks            int64                              `json:"cash_ticks"`
	Accounting           string                             `json:"accounting"`
	Pending              []livePendingSnapshot              `json:"pending,omitempty"`
	Positions            map[string]livePositionSnapshot    `json:"positions,omitempty"`
	RealizedPnLTicks     int64                              `json:"realized_pnl_ticks"`
	InterestEarnedTicks  int64                              `json:"interest_earned_ticks"`
	DividendsEarnedTicks int64                              `json:"dividends_earned_ticks"`
	FeesPaidTicks        int64                              `json:"fees_paid_ticks"`
	TaxesPaidTicks       int64                              `json:"taxes_paid_ticks"`
	StrategyState        liveStrategyStateSnapshot          `json:"strategy_state,omitempty"`
	AppliedFills         map[string]liveAppliedFillSnapshot `json:"applied_fills"`
	BookedLossTicks      map[string]int64                   `json:"booked_loss_ticks"`
	Distributions        liveDistributionBook               `json:"distributions,omitzero"`
}

func formatLotAccounting(acc ledger.LotAccounting) (string, error) {
	switch acc {
	case 0, ledger.AccountingFIFO:
		return "FIFO", nil
	case ledger.AccountingAvgCost:
		return "AVG_COST", nil
	default:
		return "", fmt.Errorf("live: unsupported lot accounting %d", acc)
	}
}

func sortedTrueKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k, ok := range m {
		if ok && k != "" {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return out
}

func copyNonEmptyStrings(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		if k != "" && v != "" {
			out[k] = v
		}
	}
	return out
}

func copyPositiveInt64(src map[string]int64) map[string]int64 {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]int64, len(src))
	for k, v := range src {
		if k != "" && v > 0 {
			out[k] = v
		}
	}
	return out
}

func copyNonZeroDates(src map[string]timeline.Date) map[string]timeline.Date {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]timeline.Date, len(src))
	for sym, dt := range src {
		if sym != "" && !dt.IsZero() {
			out[sym] = dt
		}
	}
	return out
}

func copyPositiveInts(src map[string]int) map[string]int {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]int, len(src))
	for sym, ep := range src {
		if sym != "" && ep > 0 {
			out[sym] = ep
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func encodeSymbolMarkets(src map[string]instrument.Market) (map[string]string, error) {
	if len(src) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(src))
	for sym, mkt := range src {
		if sym == "" || mkt == 0 {
			continue
		}
		s, err := FormatMarket(mkt)
		if err != nil {
			return nil, err
		}
		out[sym] = s
	}
	return out, nil
}

func encodeActiveOffers(src map[string]map[string]bool) map[string][]string {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string][]string, len(src))
	for sym, offers := range src {
		if keys := sortedTrueKeys(offers); sym != "" && len(keys) > 0 {
			out[sym] = keys
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func encodeStrategyStateSnapshot(st *liveRuntimeState) (liveStrategyStateSnapshot, error) {
	symMkts, err := encodeSymbolMarkets(st.symbolMarket)
	if err != nil {
		return liveStrategyStateSnapshot{}, err
	}
	adapterSnap, err := encodeLiveAdapterState(st.adapter)
	if err != nil {
		return liveStrategyStateSnapshot{}, err
	}
	return liveStrategyStateSnapshot{
		Strategy:          st.strategy,
		Venue:             string(st.venue),
		CurrentKSTDay:     st.currentKSTDay,
		SeenRcepts:        sortedTrueKeys(st.seenRcept),
		FilledRcepts:      sortedTrueKeys(st.filledRcepts),
		TargetExit:        copyNonZeroDates(st.targetExit),
		SymbolMarket:      symMkts,
		PendingRcept:      copyNonEmptyStrings(st.pendingRcept),
		EntryAvail:        copyPositiveInt64(st.entryAvail),
		EntryEndDate:      copyNonZeroDates(st.entryEndDate),
		CancelledAvail:    copyPositiveInt64(st.cancelledAvail),
		CancelledRcept:    copyNonEmptyStrings(st.cancelledRcept),
		ActiveOfferRcepts: encodeActiveOffers(st.activeOffers),
		ExitEpoch:         copyPositiveInts(st.exitEpoch),
		ListWatermark:     encodeListWatermark(st.listWatermark),
		Filings:           encodeFilings(st.filings),
		Adapter:           adapterSnap,
	}, nil
}

func encodeSnapshotPositions(positions map[string]*ledger.Position) map[string]livePositionSnapshot {
	out := make(map[string]livePositionSnapshot, len(positions))
	for sym, pos := range positions {
		if pos == nil || pos.Qty.IsZero() {
			continue
		}
		var lots []liveTaxLotSnapshot
		if len(pos.Lots) > 0 {
			lots = make([]liveTaxLotSnapshot, len(pos.Lots))
			for i, lot := range pos.Lots {
				lots[i] = liveTaxLotSnapshot{
					QtyTicks: lot.Qty.Ticks(), CostPriceTicks: lot.CostPrice.Ticks(),
					CostBasisTicks: lot.CostBasisTicks, AcquiredDate: lot.AcquiredDate,
				}
			}
		}
		out[sym] = livePositionSnapshot{Symbol: sym, QtyTicks: pos.Qty.Ticks(), Lots: lots, CostBasisTicks: pos.CostBasisTicks}
	}
	return out
}

func saveLiveSnapshot(path string, led *ledger.Ledger, st *liveRuntimeState) error {
	if led == nil {
		return errors.New("live: nil ledger")
	}
	accStr, err := formatLotAccounting(led.Accounting)
	if err != nil {
		return err
	}
	snap := liveLedgerSnapshot{
		InitialCashTicks: led.InitialCash.Ticks(), CashTicks: led.Cash.Ticks(), Accounting: accStr,
		RealizedPnLTicks: led.RealizedPnL.Ticks(), InterestEarnedTicks: led.InterestEarned.Ticks(),
		DividendsEarnedTicks: led.DividendsEarned.Ticks(), FeesPaidTicks: led.FeesPaid.Ticks(), TaxesPaidTicks: led.TaxesPaid.Ticks(),
		AppliedFills: make(map[string]liveAppliedFillSnapshot), BookedLossTicks: make(map[string]int64),
	}
	if len(led.Pending) > 0 {
		snap.Pending = make([]livePendingSnapshot, len(led.Pending))
		for i, p := range led.Pending {
			snap.Pending[i] = livePendingSnapshot{SettleDate: p.SettleDate, AmountTicks: p.Amount.Ticks(), Tag: p.Tag}
		}
	}
	if len(led.Positions) > 0 {
		snap.Positions = encodeSnapshotPositions(led.Positions)
	}
	if st != nil {
		snap.AppliedFills = encodeAppliedFills(st.appliedFills)
		maps.Copy(snap.BookedLossTicks, st.bookedLoss)
		if snap.Distributions, err = encodeDistributions(st); err != nil {
			return err
		}
		stSnap, err := encodeStrategyStateSnapshot(st)
		if err != nil {
			return err
		}
		snap.StrategyState = stSnap
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return forward.WriteFileAtomic(path, append(raw, '\n'), 0o600)
}
