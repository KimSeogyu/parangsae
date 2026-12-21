package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"parangsae/internal/broker/kis"
	"parangsae/internal/event"
	"parangsae/internal/event/rights"
	"parangsae/internal/event/tender"
	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/forward"
	"parangsae/internal/ingest/opendart"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/secrets"
	"parangsae/internal/timeline"
)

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
	CurrentKSTDay     string                   `json:"current_kst_day,omitempty"`
	SeenRcepts        []string                 `json:"seen_rcepts,omitempty"`
	TargetExit        map[string]timeline.Date `json:"target_exit,omitempty"`
	SymbolMarket      map[string]string        `json:"symbol_market,omitempty"`
	PendingRcept      map[string]string        `json:"pending_rcept,omitempty"`
	EntryAvail        map[string]int64         `json:"entry_avail_us,omitempty"`
	CancelledAvail    map[string]int64         `json:"cancelled_avail_us,omitempty"`
	CancelledRcept    map[string]string        `json:"cancelled_rcept,omitempty"`
	ActiveOfferRcepts map[string][]string      `json:"active_offer_rcepts,omitempty"`
	FilledRcepts      []string                 `json:"filled_rcepts,omitempty"`
	ExitEpoch         map[string]int           `json:"exit_epoch,omitempty"`
}

type liveLedgerSnapshot struct {
	InitialCashTicks     int64                           `json:"initial_cash_ticks"`
	CashTicks            int64                           `json:"cash_ticks"`
	Accounting           string                          `json:"accounting"`
	Pending              []livePendingSnapshot           `json:"pending,omitempty"`
	Positions            map[string]livePositionSnapshot `json:"positions,omitempty"`
	RealizedPnLTicks     int64                           `json:"realized_pnl_ticks"`
	InterestEarnedTicks  int64                           `json:"interest_earned_ticks"`
	DividendsEarnedTicks int64                           `json:"dividends_earned_ticks"`
	FeesPaidTicks        int64                           `json:"fees_paid_ticks"`
	TaxesPaidTicks       int64                           `json:"taxes_paid_ticks"`
	StrategyState        liveStrategyStateSnapshot       `json:"strategy_state,omitempty"`
}

type liveRuntimeState struct {
	currentKSTDay  string
	seenRcept      map[string]bool
	targetExit     map[string]timeline.Date
	symbolMarket   map[string]instrument.Market
	pendingRcept   map[string]string
	entryAvail     map[string]int64
	cancelledAvail map[string]int64
	cancelledRcept map[string]string
	activeOffers   map[string]map[string]bool
	filledRcepts   map[string]bool
	exitEpoch      map[string]int
	lastOrderUs    int64
}

func newLiveRuntimeState() *liveRuntimeState {
	return &liveRuntimeState{
		seenRcept:      make(map[string]bool),
		targetExit:     make(map[string]timeline.Date),
		symbolMarket:   make(map[string]instrument.Market),
		pendingRcept:   make(map[string]string),
		entryAvail:     make(map[string]int64),
		cancelledAvail: make(map[string]int64),
		cancelledRcept: make(map[string]string),
		activeOffers:   make(map[string]map[string]bool),
		filledRcepts:   make(map[string]bool),
		exitEpoch:      make(map[string]int),
	}
}

func (st *liveRuntimeState) recordActiveOffer(sym, rceptNo string) {
	if st == nil || sym == "" || rceptNo == "" {
		return
	}
	if st.activeOffers == nil {
		st.activeOffers = make(map[string]map[string]bool)
	}
	m := st.activeOffers[sym]
	if m == nil {
		m = make(map[string]bool)
		st.activeOffers[sym] = m
	}
	m[rceptNo] = true
}

func (st *liveRuntimeState) isPostCancelRivalOffer(sym, rceptNo string) bool {
	if st == nil || sym == "" || rceptNo == "" {
		return false
	}
	cancelRc := st.cancelledRcept[sym]
	return cancelRc != "" && rceptNo > cancelRc && st.pendingRcept[sym] <= cancelRc
}

func (st *liveRuntimeState) bumpExitEpoch(sym string) {
	if st == nil || sym == "" {
		return
	}
	if st.exitEpoch == nil {
		st.exitEpoch = make(map[string]int)
	}
	st.exitEpoch[sym]++
}

func (st *liveRuntimeState) markAllSymbolOffersFilled(sym string) bool {
	if st == nil || sym == "" {
		return false
	}
	changed := false
	if rc := st.pendingRcept[sym]; rc != "" && !st.filledRcepts[rc] {
		st.filledRcepts[rc] = true
		changed = true
	}
	for rc, ok := range st.activeOffers[sym] {
		if ok && rc != "" && !st.filledRcepts[rc] && !st.isPostCancelRivalOffer(sym, rc) {
			st.filledRcepts[rc] = true
			changed = true
		}
	}
	return changed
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

func parseLotAccounting(raw string) (ledger.LotAccounting, error) {
	switch strings.TrimSpace(raw) {
	case "FIFO":
		return ledger.AccountingFIFO, nil
	case "AVG_COST":
		return ledger.AccountingAvgCost, nil
	default:
		return 0, fmt.Errorf("live: invalid lot accounting %q", raw)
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

func saveLiveSnapshot(path string, led *ledger.Ledger, st *liveRuntimeState) error {
	if led == nil {
		return errors.New("live: nil ledger")
	}
	accStr, err := formatLotAccounting(led.Accounting)
	if err != nil {
		return err
	}
	snap := liveLedgerSnapshot{
		InitialCashTicks:     led.InitialCash.Ticks(),
		CashTicks:            led.Cash.Ticks(),
		Accounting:           accStr,
		RealizedPnLTicks:     led.RealizedPnL.Ticks(),
		InterestEarnedTicks:  led.InterestEarned.Ticks(),
		DividendsEarnedTicks: led.DividendsEarned.Ticks(),
		FeesPaidTicks:        led.FeesPaid.Ticks(),
		TaxesPaidTicks:       led.TaxesPaid.Ticks(),
	}
	if len(led.Pending) > 0 {
		snap.Pending = make([]livePendingSnapshot, len(led.Pending))
		for i, p := range led.Pending {
			snap.Pending[i] = livePendingSnapshot{
				SettleDate:  p.SettleDate,
				AmountTicks: p.Amount.Ticks(),
				Tag:         p.Tag,
			}
		}
	}
	if len(led.Positions) > 0 {
		snap.Positions = make(map[string]livePositionSnapshot, len(led.Positions))
		for sym, pos := range led.Positions {
			if pos == nil || pos.Qty.IsZero() {
				continue
			}
			var lots []liveTaxLotSnapshot
			if len(pos.Lots) > 0 {
				lots = make([]liveTaxLotSnapshot, len(pos.Lots))
				for i, lot := range pos.Lots {
					lots[i] = liveTaxLotSnapshot{
						QtyTicks:       lot.Qty.Ticks(),
						CostPriceTicks: lot.CostPrice.Ticks(),
						CostBasisTicks: lot.CostBasisTicks,
						AcquiredDate:   lot.AcquiredDate,
					}
				}
			}
			snap.Positions[sym] = livePositionSnapshot{
				Symbol:         sym,
				QtyTicks:       pos.Qty.Ticks(),
				Lots:           lots,
				CostBasisTicks: pos.CostBasisTicks,
			}
		}
	}
	if st != nil {
		stSnap := liveStrategyStateSnapshot{
			CurrentKSTDay: st.currentKSTDay,
			SeenRcepts:    sortedTrueKeys(st.seenRcept),
			FilledRcepts:  sortedTrueKeys(st.filledRcepts),
		}
		if len(st.targetExit) > 0 {
			stSnap.TargetExit = make(map[string]timeline.Date, len(st.targetExit))
			for sym, dt := range st.targetExit {
				if sym != "" && !dt.IsZero() {
					stSnap.TargetExit[sym] = dt
				}
			}
		}
		if len(st.symbolMarket) > 0 {
			stSnap.SymbolMarket = make(map[string]string, len(st.symbolMarket))
			for sym, mkt := range st.symbolMarket {
				if sym != "" && mkt != 0 {
					mktStr, mErr := FormatMarket(mkt)
					if mErr != nil {
						return mErr
					}
					stSnap.SymbolMarket[sym] = mktStr
				}
			}
		}
		if len(st.pendingRcept) > 0 {
			stSnap.PendingRcept = make(map[string]string, len(st.pendingRcept))
			for sym, rc := range st.pendingRcept {
				if sym != "" && rc != "" {
					stSnap.PendingRcept[sym] = rc
				}
			}
		}
		if len(st.entryAvail) > 0 {
			stSnap.EntryAvail = make(map[string]int64, len(st.entryAvail))
			for sym, av := range st.entryAvail {
				if sym != "" && av > 0 {
					stSnap.EntryAvail[sym] = av
				}
			}
		}
		if len(st.cancelledAvail) > 0 {
			stSnap.CancelledAvail = make(map[string]int64, len(st.cancelledAvail))
			for sym, av := range st.cancelledAvail {
				if sym != "" && av > 0 {
					stSnap.CancelledAvail[sym] = av
				}
			}
		}
		if len(st.cancelledRcept) > 0 {
			stSnap.CancelledRcept = make(map[string]string, len(st.cancelledRcept))
			for sym, rc := range st.cancelledRcept {
				if sym != "" && rc != "" {
					stSnap.CancelledRcept[sym] = rc
				}
			}
		}
		if len(st.activeOffers) > 0 {
			stSnap.ActiveOfferRcepts = make(map[string][]string, len(st.activeOffers))
			for sym, offers := range st.activeOffers {
				if sym == "" {
					continue
				}
				if keys := sortedTrueKeys(offers); len(keys) > 0 {
					stSnap.ActiveOfferRcepts[sym] = keys
				}
			}
			if len(stSnap.ActiveOfferRcepts) == 0 {
				stSnap.ActiveOfferRcepts = nil
			}
		}
		if len(st.exitEpoch) > 0 {
			stSnap.ExitEpoch = make(map[string]int, len(st.exitEpoch))
			for sym, ep := range st.exitEpoch {
				if sym != "" && ep > 0 {
					stSnap.ExitEpoch[sym] = ep
				}
			}
			if len(stSnap.ExitEpoch) == 0 {
				stSnap.ExitEpoch = nil
			}
		}
		snap.StrategyState = stSnap
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return forward.WriteFileAtomic(path, raw, 0o600)
}

const maxLiveSnapshotBytes = 16 << 20

func loadLiveSnapshot(path string) (*ledger.Ledger, *liveRuntimeState, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, maxLiveSnapshotBytes+1))
	_ = f.Close()
	if readErr != nil {
		return nil, nil, readErr
	}
	if len(raw) > maxLiveSnapshotBytes {
		return nil, nil, fmt.Errorf("decode ledger snapshot: file exceeds %d bytes", maxLiveSnapshotBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var snap liveLedgerSnapshot
	if err := dec.Decode(&snap); err != nil {
		return nil, nil, fmt.Errorf("decode ledger snapshot: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, nil, errors.New("decode ledger snapshot: unexpected trailing JSON data")
	}
	acc, err := parseLotAccounting(snap.Accounting)
	if err != nil {
		return nil, nil, err
	}
	if snap.InitialCashTicks < 0 {
		return nil, nil, fmt.Errorf("decode ledger snapshot: negative initial_cash_ticks %d", snap.InitialCashTicks)
	}
	if snap.CashTicks < 0 && len(snap.Positions) == 0 {
		return nil, nil, fmt.Errorf("decode ledger snapshot: negative cash_ticks %d without covering positions", snap.CashTicks)
	}
	if snap.FeesPaidTicks < 0 || snap.TaxesPaidTicks < 0 || snap.InterestEarnedTicks < 0 || snap.DividendsEarnedTicks < 0 {
		return nil, nil, errors.New("decode ledger snapshot: negative cumulative fee/tax/income field")
	}
	led := &ledger.Ledger{
		InitialCash:     fixed.NewCash(snap.InitialCashTicks),
		Cash:            fixed.NewCash(snap.CashTicks),
		Positions:       make(map[string]*ledger.Position, len(snap.Positions)),
		RealizedPnL:     fixed.NewCash(snap.RealizedPnLTicks),
		FeesPaid:        fixed.NewCash(snap.FeesPaidTicks),
		TaxesPaid:       fixed.NewCash(snap.TaxesPaidTicks),
		InterestEarned:  fixed.NewCash(snap.InterestEarnedTicks),
		DividendsEarned: fixed.NewCash(snap.DividendsEarnedTicks),
		Accounting:      acc,
	}
	if len(snap.Pending) > 0 {
		led.Pending = make([]ledger.PendingSettlement, len(snap.Pending))
		for i, p := range snap.Pending {
			if p.SettleDate.IsZero() || p.AmountTicks <= 0 {
				return nil, nil, fmt.Errorf("decode ledger snapshot: invalid pending settlement[%d]", i)
			}
			led.Pending[i] = ledger.PendingSettlement{
				SettleDate: p.SettleDate,
				Amount:     fixed.NewCash(p.AmountTicks),
				Tag:        p.Tag,
			}
		}
	}
	marks := make(map[string]fixed.Price, len(snap.Positions))
	unitPx, _ := fixed.PriceFromInt(1)
	for sym, pSnap := range snap.Positions {
		symTrim := strings.TrimSpace(sym)
		if symTrim == "" || sym != symTrim || (pSnap.Symbol != "" && pSnap.Symbol != symTrim) {
			return nil, nil, fmt.Errorf("decode ledger snapshot: invalid position symbol key %q", sym)
		}
		if _, dup := led.Positions[symTrim]; dup {
			return nil, nil, fmt.Errorf("decode ledger snapshot: duplicate position symbol %q", symTrim)
		}
		if pSnap.QtyTicks <= 0 || pSnap.CostBasisTicks <= 0 {
			return nil, nil, fmt.Errorf("decode ledger snapshot: invalid position %s qty or cost basis", symTrim)
		}
		qty, qErr := fixed.NewQty(pSnap.QtyTicks)
		if qErr != nil {
			return nil, nil, qErr
		}
		var lots []ledger.TaxLot
		if acc == ledger.AccountingFIFO {
			if len(pSnap.Lots) == 0 {
				return nil, nil, fmt.Errorf("decode ledger snapshot: missing FIFO tax lots for %s", symTrim)
			}
			var lotQtySum int64
			var lotBasisSum int64
			lots = make([]ledger.TaxLot, len(pSnap.Lots))
			for i, lSnap := range pSnap.Lots {
				if lSnap.QtyTicks <= 0 || lSnap.CostPriceTicks <= 0 || lSnap.CostBasisTicks <= 0 {
					return nil, nil, fmt.Errorf("decode ledger snapshot: invalid FIFO lot[%d] for %s", i, symTrim)
				}
				lq, lqErr := fixed.NewQty(lSnap.QtyTicks)
				if lqErr != nil {
					return nil, nil, lqErr
				}
				lp, lpErr := fixed.NewPrice(lSnap.CostPriceTicks)
				if lpErr != nil {
					return nil, nil, lpErr
				}
				lotQtySum, err = fixed.CheckedAdd(lotQtySum, lSnap.QtyTicks)
				if err != nil {
					return nil, nil, err
				}
				lotBasisSum, err = fixed.CheckedAdd(lotBasisSum, lSnap.CostBasisTicks)
				if err != nil {
					return nil, nil, err
				}
				lots[i] = ledger.TaxLot{
					Qty:            lq,
					CostPrice:      lp,
					CostBasisTicks: lSnap.CostBasisTicks,
					AcquiredDate:   lSnap.AcquiredDate,
				}
			}
			if lotQtySum != pSnap.QtyTicks || lotBasisSum != pSnap.CostBasisTicks {
				return nil, nil, fmt.Errorf("decode ledger snapshot: FIFO lot sum mismatch for %s", symTrim)
			}
		} else if len(pSnap.Lots) > 0 {
			return nil, nil, fmt.Errorf("decode ledger snapshot: unexpected lots in avg-cost position %s", symTrim)
		}
		led.Positions[symTrim] = &ledger.Position{
			Symbol:         symTrim,
			Qty:            qty,
			Lots:           lots,
			CostBasisTicks: pSnap.CostBasisTicks,
		}
		marks[symTrim] = unitPx
	}
	if err := led.VerifyConservation(marks); err != nil {
		return nil, nil, fmt.Errorf("decode ledger snapshot: %w", err)
	}

	st := newLiveRuntimeState()
	st.currentKSTDay = strings.TrimSpace(snap.StrategyState.CurrentKSTDay)
	for _, rcept := range snap.StrategyState.SeenRcepts {
		if rc := strings.TrimSpace(rcept); rc != "" {
			st.seenRcept[rc] = true
		}
	}
	for _, rcept := range snap.StrategyState.FilledRcepts {
		if rc := strings.TrimSpace(rcept); rc != "" {
			st.filledRcepts[rc] = true
		}
	}
	for sym, dt := range snap.StrategyState.TargetExit {
		if s := strings.TrimSpace(sym); s != "" && !dt.IsZero() {
			st.targetExit[s] = dt
		}
	}
	for sym, mktStr := range snap.StrategyState.SymbolMarket {
		s := strings.TrimSpace(sym)
		if s == "" {
			continue
		}
		mkt, mErr := ParseMarket(mktStr)
		if mErr != nil {
			return nil, nil, mErr
		}
		st.symbolMarket[s] = mkt
	}
	for sym, rc := range snap.StrategyState.PendingRcept {
		if s := strings.TrimSpace(sym); s != "" && strings.TrimSpace(rc) != "" {
			st.pendingRcept[s] = strings.TrimSpace(rc)
		}
	}
	for sym, av := range snap.StrategyState.EntryAvail {
		if s := strings.TrimSpace(sym); s != "" && av > 0 {
			st.entryAvail[s] = av
		}
	}
	for sym, av := range snap.StrategyState.CancelledAvail {
		if s := strings.TrimSpace(sym); s != "" && av > 0 {
			st.cancelledAvail[s] = av
		}
	}
	for sym, rc := range snap.StrategyState.CancelledRcept {
		if s := strings.TrimSpace(sym); s != "" && strings.TrimSpace(rc) != "" {
			st.cancelledRcept[s] = strings.TrimSpace(rc)
		}
	}
	for sym, offers := range snap.StrategyState.ActiveOfferRcepts {
		s := strings.TrimSpace(sym)
		if s == "" {
			continue
		}
		for _, rc := range offers {
			if rTrim := strings.TrimSpace(rc); rTrim != "" {
				st.recordActiveOffer(s, rTrim)
			}
		}
	}
	for sym, ep := range snap.StrategyState.ExitEpoch {
		s := strings.TrimSpace(sym)
		if s == "" {
			continue
		}
		if ep < 0 {
			return nil, nil, fmt.Errorf("decode ledger snapshot: negative exit_epoch for %s", s)
		}
		if ep > 0 {
			st.exitEpoch[s] = ep
		}
	}
	return led, st, nil
}

func resolveLiveStrategy(raw string) (string, event.Parser, error) {
	key := strings.TrimSpace(raw)
	switch key {
	case "tender":
		return (&tenderExchangeStrat{minDiscountBps: 100}).Name(), tender.Parser{}, nil
	case "rights":
		return (&rightsExchangeStrat{}).Name(), rights.Parser{}, nil
	default:
		return "", nil, fmt.Errorf("unknown or unsupported live --strategy %q", raw)
	}
}

type liveQuoteProvider interface {
	FetchSymbolMeta(ctx context.Context, symbol string) (kis.SymbolMeta, error)
	FetchCurrentPrice(ctx context.Context, symbol string) (fixed.Price, error)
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
		q := acct.Positions[sym]
		var px fixed.Price
		var basisTicks int64
		if quotes != nil {
			fetched, pErr := quotes.FetchCurrentPrice(ctx, sym)
			if pErr != nil {
				return nil, fmt.Errorf("fetch bootstrap price for %s: %w", sym, pErr)
			}
			if fetched.Ticks() > 0 {
				notional, nErr := fixed.CalcNotional(fetched, q)
				if nErr != nil {
					return nil, nErr
				}
				px = fetched
				basisTicks = notional.Ticks()
			}
		}
		var addErr error
		initTicks, addErr = fixed.CheckedAdd(initTicks, basisTicks)
		if addErr != nil {
			return nil, addErr
		}
		led.Positions[sym] = &ledger.Position{
			Symbol: sym,
			Qty:    q,
			Lots: []ledger.TaxLot{
				{
					Qty:            q,
					CostPrice:      px,
					CostBasisTicks: basisTicks,
					AcquiredDate:   todayDate,
				},
			},
			CostBasisTicks: basisTicks,
		}
	}
	led.InitialCash = fixed.NewCash(initTicks)
	return led, nil
}

func livePosQty(led *ledger.Ledger, sym string) fixed.Qty {
	if led == nil {
		return fixed.Qty{}
	}
	if pos := led.Positions[sym]; pos != nil {
		return pos.Qty
	}
	return fixed.Qty{}
}

func liveHeldSymbols(led *ledger.Ledger) []string {
	if led == nil || len(led.Positions) == 0 {
		return nil
	}
	out := make([]string, 0, len(led.Positions))
	for sym, pos := range led.Positions {
		if pos != nil && !pos.Qty.IsZero() {
			out = append(out, sym)
		}
	}
	sort.Strings(out)
	return out
}

func sizeLiveEntry(remCashTicks int64, spot fixed.Price, maxOrderKRW fixed.Notional) (fixed.Qty, int64, bool) {
	qty, reservedTicks, ok := sizeFiveSlotEntry(remCashTicks, spot)
	if !ok {
		return fixed.Qty{}, 0, false
	}
	if maxOrderKRW.Ticks() <= 0 {
		return qty, reservedTicks, true
	}
	notional, err := fixed.CalcNotional(spot, qty)
	if err != nil {
		return fixed.Qty{}, 0, false
	}
	if notional.Ticks() <= maxOrderKRW.Ticks() {
		return qty, reservedTicks, true
	}
	maxShares := maxOrderKRW.Ticks() / spot.Ticks()
	if maxShares <= 0 {
		return fixed.Qty{}, 0, false
	}
	unitCostTicks, err := fixed.MulDivCeil(spot.Ticks(), fixed.BpsDenom+buyReserveHeadroomBps, fixed.BpsDenom)
	if err != nil || unitCostTicks <= 0 {
		return fixed.Qty{}, 0, false
	}
	clampedQty, err := fixed.QtyFromInt(maxShares)
	if err != nil {
		return fixed.Qty{}, 0, false
	}
	clampedReserved, err := fixed.CheckedMul(maxShares, unitCostTicks)
	if err != nil || clampedReserved <= 0 || clampedReserved > remCashTicks {
		return fixed.Qty{}, 0, false
	}
	return clampedQty, clampedReserved, true
}

type liveRunner struct {
	guard           *execution.GuardedExecutor
	wal             *execution.WAL
	dart            *opendart.Client
	quotes          liveQuoteProvider
	parser          event.Parser
	strategyName    string
	maxOrderKRW     fixed.Notional
	detailTypes     []string
	cacheDir        string
	ledgerStatePath string
	led             *ledger.Ledger
	state           *liveRuntimeState
	logger          *slog.Logger
}

func (r *liveRunner) nextOrderSeq(nowUs int64) int64 {
	if nowUs <= r.state.lastOrderUs {
		nowUs = r.state.lastOrderUs + 1
	}
	r.state.lastOrderUs = nowUs
	return nowUs
}

func (r *liveRunner) uniqueWALOrderEntries() []execution.OrderEntry {
	if r.wal == nil || r.guard == nil {
		return nil
	}
	recs := r.wal.Records()
	seen := make(map[string]bool, len(recs))
	var out []execution.OrderEntry
	for _, rec := range recs {
		if rec.ClientOrderID == "" || seen[rec.ClientOrderID] {
			continue
		}
		seen[rec.ClientOrderID] = true
		if e, ok := r.guard.Order(rec.ClientOrderID); ok {
			out = append(out, e)
		}
	}
	return out
}

func isLiveOrderActiveAtVenue(e execution.OrderEntry) bool {
	if e.State == execution.StateUnknown {
		return true
	}
	if e.State == execution.StatePendingNew {
		return e.Sent
	}
	return e.State.IsWorking()
}

func isLiveOrderOpenWorking(e execution.OrderEntry) bool {
	if e.State == execution.StatePendingNew {
		return e.Sent
	}
	return e.State == execution.StateAcked ||
		e.State == execution.StatePartiallyFilled ||
		e.State == execution.StatePendingCancel
}

func (r *liveRunner) hasActiveSymbolOrder(sym string) bool {
	for _, e := range r.uniqueWALOrderEntries() {
		if e.Symbol == sym && isLiveOrderActiveAtVenue(e) {
			return true
		}
	}
	return false
}

func (r *liveRunner) hasClosedExitIntent(intentID string) bool {
	for _, e := range r.uniqueWALOrderEntries() {
		if e.IntentID == intentID && e.State.IsTerminal() {
			return true
		}
	}
	return false
}

func (r *liveRunner) openWorkingBuyOrderIDs(sym string) []string {
	var cids []string
	for _, e := range r.uniqueWALOrderEntries() {
		if e.Symbol == sym && e.Side == ledger.SideBuy && isLiveOrderOpenWorking(e) {
			cids = append(cids, e.ClientOrderID)
		}
	}
	sort.Strings(cids)
	return cids
}

func (r *liveRunner) availableEntryCashTicks() int64 {
	rem := r.led.Cash.Ticks()
	for _, e := range r.uniqueWALOrderEntries() {
		if e.Side != ledger.SideBuy || !isLiveOrderActiveAtVenue(e) {
			continue
		}
		remQtyTicks := e.OrderQty.Ticks() - e.FilledQty.Ticks()
		if remQtyTicks <= 0 {
			continue
		}
		px := e.RefPrice
		if px.IsZero() {
			px = e.ExpectedPrice
		}
		if px.IsZero() {
			continue
		}
		remQty, err := fixed.NewQty(remQtyTicks)
		if err != nil {
			continue
		}
		notional, err := fixed.CalcNotionalCeil(px, remQty)
		if err != nil {
			continue
		}
		reserve, err := fixed.MulDivCeil(notional.Ticks(), fixed.BpsDenom+buyReserveHeadroomBps, fixed.BpsDenom)
		if err != nil {
			continue
		}
		rem -= reserve
	}
	if rem < 0 {
		return 0
	}
	return rem
}

func buildExactNotionalFillEvents(fillDate, settleDate timeline.Date, sym string, side ledger.Side, qty fixed.Qty, fillPx fixed.Price, targetNotional, fee, tax fixed.Notional) ([]ledger.FillEvent, error) {
	if qty.IsZero() {
		return nil, nil
	}
	if fillPx.IsZero() && targetNotional.Ticks() > 0 {
		pxTicks, err := fixed.MulDivTrunc(targetNotional.Ticks(), fixed.Scale, qty.Ticks())
		if err != nil {
			return nil, err
		}
		fillPx, err = fixed.NewPrice(pxTicks)
		if err != nil {
			return nil, err
		}
	}
	if targetNotional.Ticks() <= 0 || qty.WholeInt() < 2 || qty.Ticks()%fixed.Scale != 0 {
		return []ledger.FillEvent{{
			Date:       fillDate,
			SettleDate: settleDate,
			Symbol:     sym,
			Side:       side,
			Qty:        qty,
			Price:      fillPx,
			Fee:        fee,
			Tax:        tax,
		}}, nil
	}
	singleNotional, err := fixed.CalcNotional(fillPx, qty)
	if err != nil {
		return nil, err
	}
	if singleNotional == targetNotional {
		return []ledger.FillEvent{{
			Date:       fillDate,
			SettleDate: settleDate,
			Symbol:     sym,
			Side:       side,
			Qty:        qty,
			Price:      fillPx,
			Fee:        fee,
			Tax:        tax,
		}}, nil
	}
	baseTicks, err := fixed.MulDivTrunc(targetNotional.Ticks(), fixed.Scale, qty.Ticks())
	if err != nil {
		return nil, err
	}
	basePx, err := fixed.NewPrice(baseTicks)
	if err != nil {
		return nil, err
	}
	singleBase, err := fixed.CalcNotional(basePx, qty)
	if err != nil {
		return nil, err
	}
	if singleBase == targetNotional {
		return []ledger.FillEvent{{
			Date:       fillDate,
			SettleDate: settleDate,
			Symbol:     sym,
			Side:       side,
			Qty:        qty,
			Price:      basePx,
			Fee:        fee,
			Tax:        tax,
		}}, nil
	}
	q1, err := fixed.QtyFromInt(qty.WholeInt() - 1)
	if err != nil {
		return nil, err
	}
	n1, err := fixed.CalcNotional(basePx, q1)
	if err != nil {
		return nil, err
	}
	remTicks, err := fixed.CheckedSub(targetNotional.Ticks(), n1.Ticks())
	if err != nil {
		return nil, err
	}
	p2, err := fixed.NewPrice(remTicks)
	if err != nil {
		return nil, err
	}
	q2, err := fixed.QtyFromInt(1)
	if err != nil {
		return nil, err
	}
	zeroNotional, _ := fixed.NewNotional(0)
	return []ledger.FillEvent{
		{
			Date:       fillDate,
			SettleDate: settleDate,
			Symbol:     sym,
			Side:       side,
			Qty:        q1,
			Price:      basePx,
			Fee:        zeroNotional,
			Tax:        zeroNotional,
		},
		{
			Date:       fillDate,
			SettleDate: settleDate,
			Symbol:     sym,
			Side:       side,
			Qty:        q2,
			Price:      p2,
			Fee:        fee,
			Tax:        tax,
		},
	}, nil
}

func (r *liveRunner) recordFillEventsAndLoss(fillDate timeline.Date, clientOrderID string, events []ledger.FillEvent) error {
	if len(events) == 0 {
		return nil
	}
	prevRealizedTicks := r.led.RealizedPnL.Ticks()
	snap := r.led.Clone()
	var totalCostTicks int64
	for _, ev := range events {
		if err := r.led.ApplyFill(ev); err != nil {
			r.led = snap
			r.logger.Error("apply fill to local ledger failed", "client_order_id", clientOrderID, "err", err)
			return err
		}
		cTicks, cErr := fixed.CheckedAdd(ev.Fee.Ticks(), ev.Tax.Ticks())
		if cErr != nil {
			r.led = snap
			return cErr
		}
		var addErr error
		totalCostTicks, addErr = fixed.CheckedAdd(totalCostTicks, cTicks)
		if addErr != nil {
			r.led = snap
			return addErr
		}
	}
	lastEv := events[len(events)-1]
	if lastEv.Side == ledger.SideBuy {
		r.state.markAllSymbolOffersFilled(lastEv.Symbol)
	} else if lastEv.Side == ledger.SideSell && livePosQty(r.led, lastEv.Symbol).IsZero() && !r.hasActiveSymbolOrder(lastEv.Symbol) {
		r.state.markAllSymbolOffersFilled(lastEv.Symbol)
		r.state.bumpExitEpoch(lastEv.Symbol)
		delete(r.state.targetExit, lastEv.Symbol)
		delete(r.state.pendingRcept, lastEv.Symbol)
		delete(r.state.entryAvail, lastEv.Symbol)
		delete(r.state.symbolMarket, lastEv.Symbol)
	}
	if err := saveLiveSnapshot(r.ledgerStatePath, r.led, r.state); err != nil {
		r.logger.Error("persist ledger snapshot after fill failed", "client_order_id", clientOrderID, "err", err)
		return err
	}
	pnlDelta, err := fixed.CheckedSub(r.led.RealizedPnL.Ticks(), prevRealizedTicks)
	if err != nil {
		return err
	}
	pnlDelta, err = fixed.CheckedSub(pnlDelta, totalCostTicks)
	if err != nil {
		return err
	}
	if pnlDelta < 0 {
		lossTicks, negErr := fixed.CheckedSub(0, pnlDelta)
		if negErr != nil {
			return negErr
		}
		if lErr := r.guard.AddDailyLoss(fillDate, fixed.NewCash(lossTicks)); lErr != nil {
			r.logger.Error("record daily loss failed", "client_order_id", clientOrderID, "err", lErr)
			return lErr
		}
	}
	return nil
}

func (r *liveRunner) recordFillAndLoss(fillDate timeline.Date, clientOrderID string, ev ledger.FillEvent) error {
	return r.recordFillEventsAndLoss(fillDate, clientOrderID, []ledger.FillEvent{ev})
}

func (r *liveRunner) applyDispatchedFill(todayDate timeline.Date, ord execution.OrderRequest, rep execution.OrderReport) error {
	fillPx := rep.AvgFillPrice
	if fillPx.IsZero() {
		fillPx = ord.ExpectedPrice
	}
	settleDate := instrument.AddKRXTradingDays(todayDate, 2)
	if ord.Market == instrument.MarketUS {
		settleDate = instrument.AddNYSETradingDays(todayDate, 1)
	}
	events, err := buildExactNotionalFillEvents(todayDate, settleDate, ord.Symbol, ord.Side, rep.FilledQty, fillPx, rep.CumFillNotional, rep.Fee, rep.Tax)
	if err != nil {
		return err
	}
	return r.recordFillEventsAndLoss(todayDate, ord.ClientOrderID, events)
}

func (r *liveRunner) applyFillDelta(todayDate timeline.Date, delta execution.FillDelta) error {
	if delta.DeltaQty.IsZero() {
		return nil
	}
	ordEntry, hasOrd := r.guard.Order(delta.ClientOrderID)
	fillDate := todayDate
	if hasOrd && ordEntry.SentAtMicros > 0 {
		if sd := timeline.DateFromKSTMicros(ordEntry.SentAtMicros); !sd.IsZero() {
			fillDate = sd
		}
	}
	effMarket := delta.Market
	if effMarket == 0 && hasOrd {
		effMarket = ordEntry.Market
	}
	if effMarket == 0 {
		effMarket = r.state.symbolMarket[delta.Symbol]
	}
	if effMarket == 0 {
		effMarket = instrument.MarketKRXKOSPI
	}
	fillPx := delta.FillPrice
	if fillPx.IsZero() && delta.DeltaNotional.Ticks() > 0 {
		pxTicks, err := fixed.MulDivTrunc(delta.DeltaNotional.Ticks(), fixed.Scale, delta.DeltaQty.Ticks())
		if err != nil {
			return err
		}
		var pErr error
		fillPx, pErr = fixed.NewPrice(pxTicks)
		if pErr != nil {
			return pErr
		}
	}
	if fillPx.IsZero() && hasOrd {
		fillPx = ordEntry.ExpectedPrice
		if fillPx.IsZero() {
			fillPx = ordEntry.RefPrice
		}
	}
	settleDate := instrument.AddKRXTradingDays(fillDate, 2)
	if effMarket == instrument.MarketUS {
		settleDate = instrument.AddNYSETradingDays(fillDate, 1)
	}
	sched := instrument.DefaultKRXSchedule(effMarket)
	deltaNotional := delta.DeltaNotional
	if deltaNotional.Ticks() <= 0 {
		var nErr error
		deltaNotional, nErr = fixed.CalcNotional(fillPx, delta.DeltaQty)
		if nErr != nil {
			return nErr
		}
	}
	feeBps := sched.SellFeeBps
	if delta.Side == ledger.SideBuy {
		feeBps = sched.BuyFeeBps
	}
	fee, err := deltaNotional.FeeCeil(feeBps)
	if err != nil {
		return err
	}
	tax, _ := fixed.NewNotional(0)
	if delta.Side == ledger.SideSell {
		tax, err = deltaNotional.FeeCeil(sched.SellTaxBpsForMarket(effMarket, settleDate))
		if err != nil {
			return err
		}
	}
	events, err := buildExactNotionalFillEvents(fillDate, settleDate, delta.Symbol, delta.Side, delta.DeltaQty, fillPx, deltaNotional, fee, tax)
	if err != nil {
		return err
	}
	return r.recordFillEventsAndLoss(fillDate, delta.ClientOrderID, events)
}

func (r *liveRunner) syncWorkingOrders(ctx context.Context, todayDate timeline.Date) error {
	deltas, syncErr := r.guard.SyncWorkingOrders(ctx, todayDate)
	var applyErr error
	for _, d := range deltas {
		if err := r.applyFillDelta(todayDate, d); err != nil && applyErr == nil {
			applyErr = err
		}
	}
	if applyErr != nil {
		return applyErr
	}
	return syncErr
}

func (r *liveRunner) cancelWorkingOrder(ctx context.Context, todayDate timeline.Date, clientOrderID string) error {
	prevEntry, ok := r.guard.Order(clientOrderID)
	if !ok {
		return fmt.Errorf("%w: %s", execution.ErrInvalidOrder, clientOrderID)
	}
	rep, cancelErr := r.guard.CancelOrder(ctx, clientOrderID)
	if errors.Is(cancelErr, execution.ErrCancelDenied) {
		if syncErr := r.syncWorkingOrders(ctx, todayDate); syncErr != nil {
			return syncErr
		}
		if afterSync, hasSync := r.guard.Order(clientOrderID); hasSync && afterSync.State.IsTerminal() {
			return nil
		}
		return cancelErr
	}
	afterEntry, hasAfter := r.guard.Order(clientOrderID)
	cumFilled := rep.FilledQty
	if hasAfter && afterEntry.FilledQty.Ticks() > cumFilled.Ticks() {
		cumFilled = afterEntry.FilledQty
	}
	if cumFilled.Ticks() > prevEntry.FilledQty.Ticks() {
		deltaTicks, subErr := fixed.CheckedSub(cumFilled.Ticks(), prevEntry.FilledQty.Ticks())
		if subErr != nil {
			return subErr
		}
		deltaQty, qErr := fixed.NewQty(deltaTicks)
		if qErr != nil {
			return qErr
		}
		cumNotional := rep.CumFillNotional
		if hasAfter && afterEntry.FilledNotional.Ticks() > cumNotional.Ticks() {
			cumNotional = afterEntry.FilledNotional
		}
		if cumNotional.Ticks() == 0 && rep.AvgFillPrice.Ticks() > 0 {
			if cn, cnErr := fixed.CalcNotional(rep.AvgFillPrice, cumFilled); cnErr == nil {
				cumNotional = cn
			}
		}
		var deltaNotional fixed.Notional
		slicePx := rep.AvgFillPrice
		if cumNotional.Ticks() > prevEntry.FilledNotional.Ticks() {
			dnTicks, dnErr := fixed.CheckedSub(cumNotional.Ticks(), prevEntry.FilledNotional.Ticks())
			if dnErr != nil {
				return dnErr
			}
			var nErr error
			deltaNotional, nErr = fixed.NewNotional(dnTicks)
			if nErr != nil {
				return nErr
			}
			pxTicks, pErr := fixed.MulDivTrunc(deltaNotional.Ticks(), fixed.Scale, deltaQty.Ticks())
			if pErr != nil {
				return pErr
			}
			slicePx, pErr = fixed.NewPrice(pxTicks)
			if pErr != nil {
				return pErr
			}
		}
		curState := rep.State
		if hasAfter && afterEntry.State != 0 {
			curState = afterEntry.State
		}
		if err := r.applyFillDelta(todayDate, execution.FillDelta{
			ClientOrderID: clientOrderID,
			IntentID:      prevEntry.IntentID,
			Symbol:        prevEntry.Symbol,
			Market:        prevEntry.Market,
			Side:          prevEntry.Side,
			DeltaQty:      deltaQty,
			DeltaNotional: deltaNotional,
			CumFilledQty:  cumFilled,
			FillPrice:     slicePx,
			State:         curState,
		}); err != nil {
			return err
		}
	}
	return cancelErr
}

func (r *liveRunner) pollOnce(pollCtx context.Context, now time.Time) error {
	nowUs := timeline.UtcMicros(now.UTC().UnixMicro())
	if nowUs <= 0 {
		nowUs = 1
	}
	todayDate := timeline.DateFromKSTMicros(nowUs)
	todayCompact := todayDate.Compact()

	pollFailed := false
	if err := r.syncWorkingOrders(pollCtx, todayDate); err != nil {
		r.logger.Error("sync working orders failed", "date", todayDate.ISO(), "err", err)
		pollFailed = true
	}

	stateDirty := false
	if r.state.currentKSTDay != todayCompact {
		r.state.currentKSTDay = todayCompact
		r.state.seenRcept = make(map[string]bool)
		activePending := make(map[string]bool, len(r.state.pendingRcept))
		for _, rc := range r.state.pendingRcept {
			if rc != "" {
				activePending[rc] = true
			}
		}
		for rc := range r.state.filledRcepts {
			if activePending[rc] || len(rc) < 8 {
				continue
			}
			if dt, pErr := timeline.ParseDate(rc[:8]); pErr == nil && todayDate.DaysSince(dt) > 400 {
				delete(r.state.filledRcepts, rc)
			}
		}
		for sym, offers := range r.state.activeOffers {
			for rc := range offers {
				if activePending[rc] || len(rc) < 8 {
					continue
				}
				if dt, pErr := timeline.ParseDate(rc[:8]); pErr == nil && todayDate.DaysSince(dt) > 400 {
					delete(offers, rc)
				}
			}
			if len(offers) == 0 {
				delete(r.state.activeOffers, sym)
			}
		}
		stateDirty = true
	}
	prevPending := len(r.led.Pending)
	if err := r.led.SettlePending(todayDate); err != nil {
		r.logger.Error("settle pending cash failed", "date", todayDate.ISO(), "err", err)
		return err
	}
	if len(r.led.Pending) != prevPending {
		stateDirty = true
	}

	for _, sym := range liveHeldSymbols(r.led) {
		if r.state.markAllSymbolOffersFilled(sym) {
			stateDirty = true
		}
	}
	for sym := range r.state.targetExit {
		if livePosQty(r.led, sym).IsZero() && !r.hasActiveSymbolOrder(sym) {
			r.state.bumpExitEpoch(sym)
			delete(r.state.targetExit, sym)
			delete(r.state.pendingRcept, sym)
			delete(r.state.entryAvail, sym)
			delete(r.state.symbolMarket, sym)
			stateDirty = true
		}
	}

	const maxIntradayPages = 50
	var matchedItems []opendart.ListItem
	batchSeen := make(map[string]bool)
	dts := r.detailTypes
	if len(dts) == 0 {
		dts = []string{""}
	}
	for _, dtTy := range dts {
		for page := 1; page <= maxIntradayPages; page++ {
			resp, err := r.dart.FetchListPage(pollCtx, todayCompact, todayCompact, dtTy, page)
			if err != nil {
				r.logger.Error("intraday opendart poll failed", "detail_ty", dtTy, "page", page, "err", err)
				pollFailed = true
				break
			}
			for _, item := range resp.List {
				rceptNo := strings.TrimSpace(item.RceptNo)
				if rceptNo == "" || r.state.seenRcept[rceptNo] || batchSeen[rceptNo] {
					continue
				}
				stockCode := strings.TrimSpace(item.StockCode)
				if len(stockCode) != 6 || opendart.ValidateKRXSymbol(stockCode) != nil {
					continue
				}
				if strings.TrimSpace(item.CorpCls) == "N" || strings.Contains(item.Rm, "넥") {
					r.state.seenRcept[rceptNo] = true
					stateDirty = true
					continue
				}
				if !r.parser.Matches(item.ReportNm) {
					r.state.seenRcept[rceptNo] = true
					stateDirty = true
					continue
				}
				item.RceptNo = rceptNo
				item.StockCode = stockCode
				item.CorpCode = strings.TrimSpace(item.CorpCode)
				item.CorpName = strings.TrimSpace(item.CorpName)
				batchSeen[rceptNo] = true
				matchedItems = append(matchedItems, item)
			}
			limit := resp.TotalPage
			if limit > maxIntradayPages {
				limit = maxIntradayPages
			}
			if page >= limit || len(resp.List) == 0 {
				break
			}
		}
	}
	sort.Slice(matchedItems, func(i, j int) bool {
		return matchedItems[i].RceptNo < matchedItems[j].RceptNo
	})

	type evaluatedDisclosure struct {
		item   opendart.ListItem
		parsed event.ParsedDisclosure
		market instrument.Market
		spot   fixed.Price
	}
	spotCache := make(map[string]fixed.Price)
	mktCache := make(map[string]instrument.Market)
	var candidates []evaluatedDisclosure

	for _, item := range matchedItems {
		zipPath, err := r.dart.FetchDocumentZipCached(pollCtx, item.RceptNo, r.cacheDir)
		if err != nil {
			if errors.Is(err, opendart.ErrDocumentNotFound) {
				r.logger.Info("skipping opendart filing without xml document", "rcept_no", item.RceptNo, "report_nm", item.ReportNm)
				r.state.seenRcept[item.RceptNo] = true
				stateDirty = true
				continue
			}
			r.logger.Error("fetch opendart document zip failed", "rcept_no", item.RceptNo, "err", err)
			pollFailed = true
			continue
		}
		plainText, err := opendart.ReadZipPlainText(zipPath)
		if err != nil {
			r.logger.Error("read opendart document zip failed", "rcept_no", item.RceptNo, "err", err)
			pollFailed = true
			continue
		}
		fdt, err := parseFilingDate(item)
		if err != nil {
			fdt = todayDate
		}
		parsed, err := r.parser.Parse(item.RceptNo, fdt.ISO(), item.StockCode, item.CorpName, item.ReportNm, plainText)
		if err != nil {
			r.logger.Error("parse opendart disclosure failed", "rcept_no", item.RceptNo, "err", err)
			r.state.seenRcept[item.RceptNo] = true
			stateDirty = true
			pollFailed = true
			continue
		}
		mkt, ok := opendart.ResolveMarketFromFiling(item.CorpCls, item.Rm)
		if !ok {
			if cachedMkt, hasMkt := mktCache[item.StockCode]; hasMkt {
				mkt = cachedMkt
			} else {
				meta, mErr := r.quotes.FetchSymbolMeta(pollCtx, item.StockCode)
				if mErr != nil {
					r.logger.Error("resolve symbol market failed", "symbol", item.StockCode, "rcept_no", item.RceptNo, "err", mErr)
					pollFailed = true
					continue
				}
				mkt = meta.Market
			}
		}
		if mkt != instrument.MarketKRXKOSPI && mkt != instrument.MarketKRXKOSDAQ {
			r.logger.Error("unsupported symbol market", "symbol", item.StockCode, "market", mkt)
			pollFailed = true
			continue
		}
		mktCache[item.StockCode] = mkt

		px, hasPx := spotCache[item.StockCode]
		if !hasPx {
			fetchedPx, pErr := r.quotes.FetchCurrentPrice(pollCtx, item.StockCode)
			if pErr != nil || fetchedPx.IsZero() {
				r.logger.Error("fetch current price failed", "symbol", item.StockCode, "rcept_no", item.RceptNo, "err", pErr)
				pollFailed = true
				continue
			}
			px = fetchedPx
			spotCache[item.StockCode] = px
		}

		r.logger.Info("intraday disclosure evaluated",
			"rcept_no", item.RceptNo,
			"stock_code", item.StockCode,
			"report_nm", item.ReportNm,
			"current_price_ticks", px.Ticks(),
		)

		if r.strategyName == "kr_tender_exchange_v1" {
			if od, isOffer := parsed.Detail.(tender.OfferDoc); isOffer && od.StockCode != "" {
				r.state.recordActiveOffer(od.StockCode, item.RceptNo)
				if !r.state.isPostCancelRivalOffer(od.StockCode, item.RceptNo) &&
					(!livePosQty(r.led, od.StockCode).IsZero() || r.hasActiveSymbolOrder(od.StockCode)) {
					r.state.markAllSymbolOffersFilled(od.StockCode)
				}
				stateDirty = true
			}
			if resDoc, isRes := parsed.Detail.(tender.ResultDoc); isRes {
				if resDoc.WasCancelled && resDoc.StockCode != "" {
					sym := resDoc.StockCode
					if int64(nowUs) > r.state.cancelledAvail[sym] {
						r.state.cancelledAvail[sym] = int64(nowUs)
						stateDirty = true
					}
					if item.RceptNo > r.state.cancelledRcept[sym] {
						r.state.cancelledRcept[sym] = item.RceptNo
						stateDirty = true
					}
					if r.state.markAllSymbolOffersFilled(sym) {
						stateDirty = true
					}
					delete(r.state.activeOffers, sym)
					for _, buyCID := range r.openWorkingBuyOrderIDs(sym) {
						if cErr := r.cancelWorkingOrder(pollCtx, todayDate, buyCID); cErr != nil {
							r.logger.Error("cancel working buy on withdrawn tender failed", "symbol", sym, "client_order_id", buyCID, "err", cErr)
							pollFailed = true
						}
					}
					posQty := livePosQty(r.led, sym)
					stillActive := r.hasActiveSymbolOrder(sym)
					if posQty.IsZero() && !stillActive {
						delete(r.state.targetExit, sym)
						delete(r.state.pendingRcept, sym)
						delete(r.state.entryAvail, sym)
						delete(r.state.symbolMarket, sym)
						r.state.seenRcept[item.RceptNo] = true
						stateDirty = true
					} else {
						entryAv := r.state.entryAvail[sym]
						matchesEntry := (parsed.Supersedes != "" && parsed.Supersedes == r.state.pendingRcept[sym]) ||
							entryAv == 0 ||
							int64(nowUs) >= entryAv
						if matchesEntry {
							r.state.targetExit[sym] = todayDate
							r.state.symbolMarket[sym] = mkt
							stateDirty = true
						}
						if !stillActive {
							r.state.seenRcept[item.RceptNo] = true
							stateDirty = true
						}
					}
					continue
				}
				r.state.seenRcept[item.RceptNo] = true
				stateDirty = true
				continue
			}
		}

		candidates = append(candidates, evaluatedDisclosure{
			item:   item,
			parsed: parsed,
			market: mkt,
			spot:   px,
		})
	}

	for _, sym := range liveHeldSymbols(r.led) {
		exitDate, hasExit := r.state.targetExit[sym]
		if !hasExit || todayDate.Before(exitDate) || r.hasActiveSymbolOrder(sym) {
			continue
		}
		qty := livePosQty(r.led, sym)
		if qty.IsZero() {
			continue
		}
		if r.state.markAllSymbolOffersFilled(sym) {
			stateDirty = true
		}
		mkt := mktCache[sym]
		if mkt == 0 {
			mkt = r.state.symbolMarket[sym]
		}
		if mkt == 0 {
			meta, mErr := r.quotes.FetchSymbolMeta(pollCtx, sym)
			if mErr != nil {
				r.logger.Error("resolve exit symbol market failed", "symbol", sym, "err", mErr)
				pollFailed = true
				continue
			}
			mkt = meta.Market
		}
		mktCache[sym] = mkt

		px, hasPx := spotCache[sym]
		if !hasPx {
			fetchedPx, pErr := r.quotes.FetchCurrentPrice(pollCtx, sym)
			if pErr != nil || fetchedPx.IsZero() {
				r.logger.Error("fetch exit price failed", "symbol", sym, "err", pErr)
				pollFailed = true
				continue
			}
			px = fetchedPx
			spotCache[sym] = px
		}

		prefix := "exit"
		if r.strategyName == "kr_rights_exrights_v1" {
			prefix = "rights-exit"
		}
		epoch := r.state.exitEpoch[sym]
		intentID := fmt.Sprintf("%s:%s:%s:%d", prefix, sym, todayCompact, epoch)
		for r.hasClosedExitIntent(intentID) {
			epoch++
			r.state.exitEpoch[sym] = epoch
			intentID = fmt.Sprintf("%s:%s:%s:%d", prefix, sym, todayCompact, epoch)
			stateDirty = true
		}
		uid := r.nextOrderSeq(int64(nowUs))
		ord := execution.OrderRequest{
			ClientOrderID: fmt.Sprintf("%s:%s:%s:%d", prefix, sym, todayCompact, uid),
			IntentID:      intentID,
			ApprovalEpoch: r.guard.CurrentHaltEpoch(),
			Symbol:        sym,
			Market:        mkt,
			Side:          ledger.SideSell,
			Type:          execution.OrderMarket,
			TIF:           execution.TIFDay,
			Qty:           qty,
			ExpectedPrice: px,
			DecisionTime:  timeline.NewDecisionTime(nowUs),
			Date:          todayDate,
			ReduceOnly:    true,
		}
		rep, err := r.guard.Dispatch(pollCtx, r.led, ord)
		if !rep.FilledQty.IsZero() {
			if fErr := r.applyDispatchedFill(todayDate, ord, rep); fErr != nil {
				pollFailed = true
			} else {
				stateDirty = false
			}
		}
		if (rep.State.IsTerminal() || errors.Is(err, execution.ErrOrderRejected)) &&
			!r.hasActiveSymbolOrder(sym) && !livePosQty(r.led, sym).IsZero() {
			r.state.bumpExitEpoch(sym)
			stateDirty = true
		}
		if err != nil {
			r.logger.Error("dispatch exit order failed", "symbol", sym, "client_order_id", ord.ClientOrderID, "err", err)
			pollFailed = true
		}
	}

	if r.guard.IsHalted() && len(candidates) > 0 {
		r.logger.Error("executor halted; stopping non-reduce-only dispatch", "halt_epoch", r.guard.CurrentHaltEpoch())
		pollFailed = true
	} else if len(candidates) > 0 {
		remCashTicks := r.availableEntryCashTicks()
		for _, cand := range candidates {
			if r.guard.IsHalted() {
				r.logger.Error("executor halted mid-cycle; stopping non-reduce-only dispatch", "halt_epoch", r.guard.CurrentHaltEpoch())
				pollFailed = true
				break
			}
			sym := cand.item.StockCode
			rceptNo := cand.item.RceptNo

			var exitDt timeline.Date
			var prefix string
			eligible := false

			switch r.strategyName {
			case "kr_tender_exchange_v1":
				doc, ok := cand.parsed.Detail.(tender.OfferDoc)
				if ok && doc.IsCash && !doc.IsShareSwap && !doc.IsPreferred && doc.Condition == tender.ConditionUnconditionalFull &&
					!doc.EndDate.IsZero() && instrument.AddKRXTradingDays(doc.EndDate, -2).After(todayDate) {
					cancelAv := r.state.cancelledAvail[sym]
					cancelRc := r.state.cancelledRcept[sym]
					afterCancel := (cancelRc != "" && rceptNo > cancelRc && int64(nowUs) >= cancelAv) ||
						(cancelRc == "" && (cancelAv == 0 || int64(nowUs) > cancelAv))
					if afterCancel {
						discBps, dErr := tender.DiscountBps(doc.OfferPrice, cand.spot)
						if dErr == nil && discBps.Int64() >= 100 {
							exitDt = instrument.AddKRXTradingDays(doc.EndDate, -3)
							if !exitDt.After(todayDate) {
								exitDt = instrument.AddKRXTradingDays(doc.EndDate, -2)
							}
							prefix = "entry"
							eligible = true
						}
					}
				}
			case "kr_rights_exrights_v1":
				doc, ok := cand.parsed.Detail.(rights.RightsOfferingDoc)
				if ok && !doc.IsWithdrawn && !doc.IsPreferred && doc.Method == rights.MethodShareholderAllotment && !doc.ExRightsDate.IsZero() && todayDate == doc.ExRightsDate {
					exitDt = instrument.AddKRXTradingDays(doc.ExRightsDate, 5)
					prefix = "rights-entry"
					eligible = true
				}
			}

			if !eligible || r.state.filledRcepts[rceptNo] {
				r.state.seenRcept[rceptNo] = true
				stateDirty = true
				continue
			}
			if _, hasTarget := r.state.targetExit[sym]; hasTarget {
				r.state.seenRcept[rceptNo] = true
				stateDirty = true
				continue
			}
			if !livePosQty(r.led, sym).IsZero() || r.hasActiveSymbolOrder(sym) {
				r.state.seenRcept[rceptNo] = true
				stateDirty = true
				continue
			}

			qty, reservedTicks, ok := sizeLiveEntry(remCashTicks, cand.spot, r.maxOrderKRW)
			if !ok {
				continue
			}

			uid := r.nextOrderSeq(int64(nowUs))
			ord := execution.OrderRequest{
				ClientOrderID: fmt.Sprintf("%s:%s:%s:%d", prefix, sym, rceptNo, uid),
				IntentID:      fmt.Sprintf("%s:%s:%s", prefix, sym, rceptNo),
				ApprovalEpoch: r.guard.CurrentHaltEpoch(),
				Symbol:        sym,
				Market:        cand.market,
				Side:          ledger.SideBuy,
				Type:          execution.OrderMarket,
				TIF:           execution.TIFDay,
				Qty:           qty,
				ExpectedPrice: cand.spot,
				DecisionTime:  timeline.NewDecisionTime(nowUs),
				Date:          todayDate,
			}
			rep, err := r.guard.Dispatch(pollCtx, r.led, ord)
			if err != nil {
				r.logger.Error("dispatch entry order failed", "symbol", sym, "rcept_no", rceptNo, "client_order_id", ord.ClientOrderID, "err", err)
				pollFailed = true
				if !rep.FilledQty.IsZero() {
					r.state.seenRcept[rceptNo] = true
					r.state.filledRcepts[rceptNo] = true
					r.state.targetExit[sym] = exitDt
					r.state.pendingRcept[sym] = rceptNo
					r.state.entryAvail[sym] = int64(nowUs)
					r.state.symbolMarket[sym] = cand.market
					if fErr := r.applyDispatchedFill(todayDate, ord, rep); fErr != nil {
						r.logger.Error("apply fill after dispatch error failed", "err", fErr)
					} else {
						stateDirty = false
					}
					remCashTicks = r.availableEntryCashTicks()
				} else if errors.Is(err, execution.ErrOrderRejected) {
					r.state.seenRcept[rceptNo] = true
					stateDirty = true
				} else if rep.State == execution.StateUnknown || rep.State == execution.StateAcked || rep.State == execution.StatePartiallyFilled {
					r.state.seenRcept[rceptNo] = true
					r.state.targetExit[sym] = exitDt
					r.state.pendingRcept[sym] = rceptNo
					r.state.entryAvail[sym] = int64(nowUs)
					r.state.symbolMarket[sym] = cand.market
					if sErr := saveLiveSnapshot(r.ledgerStatePath, r.led, r.state); sErr != nil {
						r.logger.Error("persist ledger snapshot after unknown order failed", "err", sErr)
					} else {
						stateDirty = false
					}
				}
				if r.guard.IsHalted() {
					break
				}
				continue
			}

			r.logger.Info("intraday entry order dispatched",
				"client_order_id", ord.ClientOrderID,
				"broker_order_id", rep.BrokerOrderID,
				"state", rep.State.String(),
				"symbol", sym,
				"qty_whole", ord.Qty.WholeInt(),
			)

			r.state.seenRcept[rceptNo] = true
			r.state.targetExit[sym] = exitDt
			r.state.pendingRcept[sym] = rceptNo
			r.state.entryAvail[sym] = int64(nowUs)
			r.state.symbolMarket[sym] = cand.market
			stateDirty = true

			if !rep.FilledQty.IsZero() {
				r.state.filledRcepts[rceptNo] = true
				if fErr := r.applyDispatchedFill(todayDate, ord, rep); fErr != nil {
					pollFailed = true
				} else {
					stateDirty = false
				}
				remCashTicks = r.availableEntryCashTicks()
				if r.guard.IsHalted() {
					pollFailed = true
					break
				}
			} else {
				remCashTicks -= reservedTicks
				if remCashTicks < 0 {
					remCashTicks = 0
				}
				if sErr := saveLiveSnapshot(r.ledgerStatePath, r.led, r.state); sErr != nil {
					r.logger.Error("persist ledger snapshot failed", "err", sErr)
					pollFailed = true
				} else {
					stateDirty = false
				}
			}
		}
	}

	if stateDirty {
		if sErr := saveLiveSnapshot(r.ledgerStatePath, r.led, r.state); sErr != nil {
			r.logger.Error("persist ledger snapshot failed", "err", sErr)
			pollFailed = true
		}
	}
	if pollFailed {
		return errors.New("live: intraday poll cycle failed")
	}
	return nil
}

func runLive(args []string) int {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	fs := flag.NewFlagSet("live", flag.ContinueOnError)
	modeStr := fs.String("mode", "paper", "execution mode: paper | live")
	confirmLive := fs.Bool("confirm-live", false, "explicit acknowledgement required for --mode=live")
	maxOrderKRW := fs.Int64("max-order-krw", 0, "hard per-order notional cap in KRW")
	maxDailyLossKRW := fs.Int64("max-daily-loss-krw", 0, "hard daily loss kill-switch in KRW")
	strategyFlag := fs.String("strategy", "tender", "strategy: tender | rights")
	provenReceipt := fs.String("proven-receipt", "", "path to PROVEN_VALID court verdict JSON")
	allowUnverified := fs.Bool("allow-unverified", false, "explicitly override verified receipt requirement")
	walPath := fs.String("wal", "./data/live/orders.wal.jsonl", "idempotent write-ahead log path")
	ledgerStatePath := fs.String("ledger-state", "./data/live/ledger_snapshot.json", "persisted local ledger JSON snapshot path")
	bootstrapFromBroker := fs.Bool("bootstrap-from-broker", false, "one-time bootstrap of --ledger-state from broker account when absent")
	resetHalt := fs.Bool("reset-halt", false, "explicit operator acknowledgement clearing halted WAL state after reconciliation")
	cashToleranceKRW := fs.Int64("cash-tolerance-krw", 0, "integer KRW cash reconciliation tolerance")
	detailTy := fs.String("detail-ty", "D004", "OpenDART detail type to poll intraday")
	pollInterval := fs.Duration("poll-interval", 30*time.Second, "intraday disclosure poll interval (>= 1s)")
	pollTimeout := fs.Duration("poll-timeout", 20*time.Second, "per-poll RPC timeout (> 0)")
	cacheDir := fs.String("cache-dir", "./data/live/dart_docs", "cache directory for intraday OpenDART disclosure ZIPs")
	kisBaseURL := fs.String("kis-base-url", "", "optional KIS OpenAPI base URL override")
	dartBaseURL := fs.String("dart-base-url", "", "optional OpenDART base URL override")
	once := fs.Bool("once", false, "run startup reconciliation and one poll cycle then exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var mode execution.Mode
	switch strings.ToLower(strings.TrimSpace(*modeStr)) {
	case "paper":
		mode = execution.ModePaper
	case "live":
		mode = execution.ModeLive
	default:
		logger.Error("invalid --mode", "mode", *modeStr)
		return 2
	}

	if *pollInterval < time.Second {
		logger.Error("invalid --poll-interval: must be >= 1s", "poll_interval_ms", (*pollInterval).Milliseconds())
		return 2
	}
	if *pollTimeout <= 0 {
		logger.Error("invalid --poll-timeout: must be > 0", "poll_timeout_ms", (*pollTimeout).Milliseconds())
		return 2
	}
	if *cashToleranceKRW < 0 {
		logger.Error("invalid --cash-tolerance-krw: must be >= 0", "cash_tolerance_krw", *cashToleranceKRW)
		return 2
	}
	cashTol, err := fixed.CashFromInt(*cashToleranceKRW)
	if err != nil {
		logger.Error("invalid --cash-tolerance-krw", "err", err)
		return 2
	}
	if strings.TrimSpace(*walPath) == "" || strings.TrimSpace(*ledgerStatePath) == "" || strings.TrimSpace(*cacheDir) == "" {
		logger.Error("--wal, --ledger-state, and --cache-dir must be non-empty")
		return 2
	}

	stratName, activeParser, err := resolveLiveStrategy(*strategyFlag)
	if err != nil {
		logger.Error("invalid --strategy", "strategy", *strategyFlag, "err", err)
		return 2
	}

	var receiptPtr *execution.VerifiedReceipt
	if *provenReceipt != "" {
		rec, rErr := execution.VerifyProvenReceiptFile(*provenReceipt, stratName)
		if rErr != nil {
			logger.Error("verify --proven-receipt failed", "err", rErr)
			return 2
		}
		receiptPtr = &rec
	}
	maxOrd, err := fixed.NotionalFromInt(*maxOrderKRW)
	if err != nil {
		logger.Error("invalid --max-order-krw", "err", err)
		return 2
	}
	maxLoss, err := fixed.NotionalFromInt(*maxDailyLossKRW)
	if err != nil {
		logger.Error("invalid --max-daily-loss-krw", "err", err)
		return 2
	}
	flags := execution.LiveSafetyFlags{
		Mode:            mode,
		ConfirmLive:     *confirmLive,
		MaxOrderKRW:     maxOrd,
		MaxDailyLossKRW: maxLoss,
		StrategyName:    stratName,
		Receipt:         receiptPtr,
		AllowUnverified: *allowUnverified,
	}
	if err := flags.Validate(); err != nil {
		logger.Error("live safety flags rejected", "err", err)
		return 2
	}

	if *bootstrapFromBroker {
		if _, statErr := os.Stat(*ledgerStatePath); statErr == nil {
			logger.Error("--ledger-state already exists; refusing --bootstrap-from-broker overwrite", "path", *ledgerStatePath)
			return 2
		} else if !errors.Is(statErr, os.ErrNotExist) {
			logger.Error("stat --ledger-state failed", "path", *ledgerStatePath, "err", statErr)
			return 1
		}
	}

	wal, err := execution.OpenWAL(*walPath)
	if err != nil {
		logger.Error("open wal failed", "err", err)
		return 1
	}
	defer func() { _ = wal.Close() }()

	store := secrets.Load()
	kisCfg, err := kis.LoadConfigFromStore(store, mode)
	if err != nil {
		logger.Error("load kis config failed", "err", err)
		return 1
	}
	if strings.TrimSpace(*kisBaseURL) != "" {
		kisCfg.BaseURL = strings.TrimSpace(*kisBaseURL)
	}
	brokerClient, err := kis.NewClient(kisCfg)
	if err != nil {
		logger.Error("init kis client failed", "err", err)
		return 1
	}

	dartKey, err := opendart.LoadKeyFromStore(store)
	if err != nil {
		logger.Error("load opendart key failed", "err", err)
		return 1
	}
	effDartURL := strings.TrimSpace(*dartBaseURL)
	if effDartURL == "" {
		effDartURL, _, _, _ = store.Lookup("OPENDART_BASE_URL")
	}
	dartClient := opendart.New(dartKey, effDartURL)

	guard, err := execution.NewGuardedExecutor(brokerClient, flags, wal)
	if err != nil {
		logger.Error("init guarded executor failed", "err", err)
		return 1
	}

	todayDate := timeline.DateFromKSTMicros(timeline.UtcMicros(time.Now().UTC().UnixMicro()))
	startupCtx, startupCancel := context.WithTimeout(ctx, *pollTimeout)
	defer startupCancel()

	var localLed *ledger.Ledger
	var runtimeState *liveRuntimeState
	loadedExistingState := false

	_, statErr := os.Stat(*ledgerStatePath)
	if statErr == nil {
		if *bootstrapFromBroker {
			logger.Error("--ledger-state already exists; refusing --bootstrap-from-broker overwrite", "path", *ledgerStatePath)
			return 2
		}
		localLed, runtimeState, err = loadLiveSnapshot(*ledgerStatePath)
		if err != nil {
			logger.Error("load --ledger-state failed", "path", *ledgerStatePath, "err", err)
			return 1
		}
		loadedExistingState = true
	} else if !errors.Is(statErr, os.ErrNotExist) {
		logger.Error("stat --ledger-state failed", "path", *ledgerStatePath, "err", statErr)
		return 1
	} else {
		if !*bootstrapFromBroker {
			logger.Error("missing --ledger-state; pass --bootstrap-from-broker for initial bootstrap", "path", *ledgerStatePath)
			return 1
		}
		localLed, err = bootstrapLedgerFromBroker(startupCtx, brokerClient, brokerClient, todayDate)
		if err != nil {
			logger.Error("bootstrap ledger from broker failed", "err", err)
			return 1
		}
		runtimeState = newLiveRuntimeState()
		runtimeState.currentKSTDay = todayDate.Compact()
		if err := saveLiveSnapshot(*ledgerStatePath, localLed, runtimeState); err != nil {
			logger.Error("persist initial --ledger-state failed", "path", *ledgerStatePath, "err", err)
			return 1
		}
		logger.Info("bootstrapped --ledger-state from broker", "path", *ledgerStatePath, "cash_ticks", localLed.Cash.Ticks(), "positions", len(localLed.Positions))
	}

	runner := &liveRunner{
		guard:           guard,
		wal:             wal,
		dart:            dartClient,
		quotes:          brokerClient,
		parser:          activeParser,
		strategyName:    stratName,
		maxOrderKRW:     maxOrd,
		detailTypes:     parseDetailTypes(*detailTy),
		cacheDir:        *cacheDir,
		ledgerStatePath: *ledgerStatePath,
		led:             localLed,
		state:           runtimeState,
		logger:          logger,
	}

	if loadedExistingState {
		if err := runner.syncWorkingOrders(startupCtx, todayDate); err != nil {
			logger.Error("startup working order sync failed", "err", err)
			return 1
		}
	}

	if err := guard.Reconcile(startupCtx, localLed, cashTol.Ticks()); err != nil {
		logger.Error("startup reconciliation failed", "err", err)
		return 1
	}
	logger.Info("startup reconciliation passed", "mode", mode.String(), "strategy", stratName, "cash_ticks", localLed.Cash.Ticks(), "positions", len(localLed.Positions))

	if guard.IsHalted() {
		if !*resetHalt {
			logger.Error("executor is halted; pass --reset-halt after verifying broker state", "halt_epoch", guard.CurrentHaltEpoch())
			return 1
		}
		if err := guard.OperatorReset(todayDate); err != nil {
			logger.Error("operator reset failed", "err", err)
			return 1
		}
		logger.Info("operator halt reset complete", "date", todayDate.ISO(), "halt_epoch", guard.CurrentHaltEpoch())
	}

	runOneCycle := func() error {
		pollCtx, cancel := context.WithTimeout(ctx, *pollTimeout)
		defer cancel()
		return runner.pollOnce(pollCtx, time.Now())
	}

	firstErr := runOneCycle()
	if *once {
		resBytes, _ := json.Marshal(guard.Residuals())
		logger.Info("single cycle complete", "residuals", string(resBytes), "halted", guard.IsHalted())
		if firstErr != nil || guard.IsHalted() {
			return 1
		}
		return 0
	}
	if ctx.Err() != nil {
		logger.Info("graceful shutdown complete", "mode", mode.String())
		return 0
	}

	ticker := time.NewTicker(*pollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			logger.Info("graceful shutdown complete", "mode", mode.String())
			return 0
		case <-ticker.C:
			_ = runOneCycle()
		}
	}
}
