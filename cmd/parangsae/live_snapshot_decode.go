package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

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

func decodeSingleTaxLot(sym string, idx int, lSnap liveTaxLotSnapshot) (ledger.TaxLot, error) {
	if lSnap.QtyTicks <= 0 || lSnap.CostPriceTicks <= 0 || lSnap.CostBasisTicks <= 0 {
		return ledger.TaxLot{}, fmt.Errorf("decode ledger snapshot: invalid FIFO lot[%d] for %s", idx, sym)
	}
	lq, err := fixed.NewQty(lSnap.QtyTicks)
	if err != nil {
		return ledger.TaxLot{}, err
	}
	lp, err := fixed.NewPrice(lSnap.CostPriceTicks)
	if err != nil {
		return ledger.TaxLot{}, err
	}
	return ledger.TaxLot{Qty: lq, CostPrice: lp, CostBasisTicks: lSnap.CostBasisTicks, AcquiredDate: lSnap.AcquiredDate}, nil
}

func decodeSnapshotLots(sym string, pSnap livePositionSnapshot, acc ledger.LotAccounting) ([]ledger.TaxLot, error) {
	if acc != ledger.AccountingFIFO {
		if len(pSnap.Lots) > 0 {
			return nil, fmt.Errorf("decode ledger snapshot: unexpected lots in avg-cost position %s", sym)
		}
		return nil, nil
	}
	if len(pSnap.Lots) == 0 {
		return nil, fmt.Errorf("decode ledger snapshot: missing FIFO tax lots for %s", sym)
	}
	var qtySum, basisSum int64
	lots := make([]ledger.TaxLot, len(pSnap.Lots))
	for i, lSnap := range pSnap.Lots {
		lot, err := decodeSingleTaxLot(sym, i, lSnap)
		if err != nil {
			return nil, err
		}
		qtySum, err = fixed.CheckedAdd(qtySum, lSnap.QtyTicks)
		if err != nil {
			return nil, err
		}
		basisSum, err = fixed.CheckedAdd(basisSum, lSnap.CostBasisTicks)
		if err != nil {
			return nil, err
		}
		lots[i] = lot
	}
	if qtySum != pSnap.QtyTicks || basisSum != pSnap.CostBasisTicks {
		return nil, fmt.Errorf("decode ledger snapshot: FIFO lot sum mismatch for %s", sym)
	}
	return lots, nil
}

func fillTrimmedSet(dst map[string]bool, items []string) {
	for _, rc := range items {
		if t := strings.TrimSpace(rc); t != "" {
			dst[t] = true
		}
	}
}

func fillTrimmedStringMap(dst, src map[string]string) {
	for k, v := range src {
		if tk, tv := strings.TrimSpace(k), strings.TrimSpace(v); tk != "" && tv != "" {
			dst[tk] = tv
		}
	}
}

func fillPositiveInt64Map(dst, src map[string]int64) {
	for k, v := range src {
		if tk := strings.TrimSpace(k); tk != "" && v > 0 {
			dst[tk] = v
		}
	}
}

func fillNonZeroDates(dst, src map[string]timeline.Date) {
	for sym, dt := range src {
		if s := strings.TrimSpace(sym); s != "" && !dt.IsZero() {
			dst[s] = dt
		}
	}
}

func decodeSymbolMarkets(src map[string]string) (map[string]instrument.Market, error) {
	out := make(map[string]instrument.Market, len(src))
	for sym, mktStr := range src {
		s := strings.TrimSpace(sym)
		if s == "" {
			continue
		}
		mkt, err := ParseMarket(mktStr)
		if err != nil {
			return nil, err
		}
		out[s] = mkt
	}
	return out, nil
}

func decodeExitEpochs(src map[string]int) (map[string]int, error) {
	out := make(map[string]int, len(src))
	for sym, ep := range src {
		s := strings.TrimSpace(sym)
		if s == "" {
			continue
		}
		if ep < 0 {
			return nil, fmt.Errorf("decode ledger snapshot: negative exit_epoch for %s", s)
		}
		if ep > 0 {
			out[s] = ep
		}
	}
	return out, nil
}

func decodeStrategyStateSnapshot(sSnap liveStrategyStateSnapshot) (*liveRuntimeState, error) {
	st := newLiveRuntimeState()
	st.currentKSTDay = strings.TrimSpace(sSnap.CurrentKSTDay)
	fillTrimmedSet(st.seenRcept, sSnap.SeenRcepts)
	fillTrimmedSet(st.filledRcepts, sSnap.FilledRcepts)
	fillTrimmedStringMap(st.pendingRcept, sSnap.PendingRcept)
	fillTrimmedStringMap(st.cancelledRcept, sSnap.CancelledRcept)
	fillPositiveInt64Map(st.entryAvail, sSnap.EntryAvail)
	fillPositiveInt64Map(st.cancelledAvail, sSnap.CancelledAvail)
	fillNonZeroDates(st.targetExit, sSnap.TargetExit)
	fillNonZeroDates(st.entryEndDate, sSnap.EntryEndDate)
	symMkts, err := decodeSymbolMarkets(sSnap.SymbolMarket)
	if err != nil {
		return nil, err
	}
	st.symbolMarket = symMkts
	for sym, offers := range sSnap.ActiveOfferRcepts {
		if s := strings.TrimSpace(sym); s != "" {
			for _, rc := range offers {
				st.recordActiveOffer(s, strings.TrimSpace(rc))
			}
		}
	}
	epochs, err := decodeExitEpochs(sSnap.ExitEpoch)
	if err != nil {
		return nil, err
	}
	st.exitEpoch = epochs
	if err := decodeRestartState(st, sSnap); err != nil {
		return nil, err
	}
	return st, nil
}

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
	led, err := decodeLedgerSnapshot(snap)
	if err != nil {
		return nil, nil, err
	}
	st, err := decodeStrategyStateSnapshot(snap.StrategyState)
	if err != nil {
		return nil, nil, err
	}
	if st.appliedFills, err = decodeAppliedFills(snap.AppliedFills); err != nil {
		return nil, nil, err
	}
	if st.bookedLoss, err = decodeBookedLoss(snap.BookedLossTicks); err != nil {
		return nil, nil, err
	}
	if st.distributions, err = decodeDistributions(snap); err != nil {
		return nil, nil, err
	}
	return led, st, nil
}

func decodeLedgerSnapshot(snap liveLedgerSnapshot) (*ledger.Ledger, error) {
	acc, err := parseLotAccounting(snap.Accounting)
	if err != nil {
		return nil, err
	}
	if snap.InitialCashTicks < 0 {
		return nil, fmt.Errorf("decode ledger snapshot: negative initial_cash_ticks %d", snap.InitialCashTicks)
	}
	if snap.FeesPaidTicks < 0 || snap.TaxesPaidTicks < 0 || snap.InterestEarnedTicks < 0 || snap.DividendsEarnedTicks < 0 {
		return nil, errors.New("decode ledger snapshot: negative cumulative fee/tax/income field")
	}
	led := &ledger.Ledger{
		InitialCash: fixed.NewCash(snap.InitialCashTicks), Cash: fixed.NewCash(snap.CashTicks),
		Positions: make(map[string]*ledger.Position, len(snap.Positions)), RealizedPnL: fixed.NewCash(snap.RealizedPnLTicks),
		FeesPaid: fixed.NewCash(snap.FeesPaidTicks), TaxesPaid: fixed.NewCash(snap.TaxesPaidTicks),
		InterestEarned: fixed.NewCash(snap.InterestEarnedTicks), DividendsEarned: fixed.NewCash(snap.DividendsEarnedTicks), Accounting: acc,
	}
	if len(snap.Pending) > 0 {
		led.Pending = make([]ledger.PendingSettlement, len(snap.Pending))
		for i, p := range snap.Pending {
			if p.SettleDate.IsZero() || p.AmountTicks <= 0 {
				return nil, fmt.Errorf("decode ledger snapshot: invalid pending settlement[%d]", i)
			}
			led.Pending[i] = ledger.PendingSettlement{SettleDate: p.SettleDate, Amount: fixed.NewCash(p.AmountTicks), Tag: p.Tag}
		}
	}
	marks, err := decodeSnapshotPositions(led, snap.Positions, acc)
	if err != nil {
		return nil, err
	}
	if err := led.VerifyConservation(marks); err != nil {
		return nil, fmt.Errorf("decode ledger snapshot: %w", err)
	}
	return led, nil
}

func decodeSnapshotPositions(led *ledger.Ledger, raw map[string]livePositionSnapshot, acc ledger.LotAccounting) (map[string]fixed.Price, error) {
	marks := make(map[string]fixed.Price, len(raw))
	unitPx, _ := fixed.PriceFromInt(1)
	for sym, pSnap := range raw {
		symTrim := strings.TrimSpace(sym)
		if symTrim == "" || sym != symTrim || (pSnap.Symbol != "" && pSnap.Symbol != symTrim) {
			return nil, fmt.Errorf("decode ledger snapshot: invalid position symbol key %q", sym)
		}
		if _, dup := led.Positions[symTrim]; dup {
			return nil, fmt.Errorf("decode ledger snapshot: duplicate position symbol %q", symTrim)
		}
		if pSnap.QtyTicks <= 0 || pSnap.CostBasisTicks <= 0 {
			return nil, fmt.Errorf("decode ledger snapshot: invalid position %s qty or cost basis", symTrim)
		}
		qty, err := fixed.NewQty(pSnap.QtyTicks)
		if err != nil {
			return nil, err
		}
		lots, err := decodeSnapshotLots(symTrim, pSnap, acc)
		if err != nil {
			return nil, err
		}
		led.Positions[symTrim] = &ledger.Position{Symbol: symTrim, Qty: qty, Lots: lots, CostBasisTicks: pSnap.CostBasisTicks}
		marks[symTrim] = unitPx
	}
	return marks, nil
}
