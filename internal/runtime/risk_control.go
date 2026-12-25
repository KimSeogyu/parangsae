package runtime

import (
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func (a *stepAcc) dispatchRiskLedger(realm spec.Realm, availUs int64, meta timeline.ControlMeta) error {
	gl := a.st.accounts[realm]
	if gl == nil {
		return fmt.Errorf("runtime: unknown realm %s", realm)
	}
	corr := a.corrFromMeta(realm, meta, spec.InstrumentID{})
	switch meta.ReasonCode {
	case "bootstrap":
		return applyCtrl(a, meta.RawJSON, func(p ledger.BootstrapRequest) ([]ledger.JournalEntry, error) {
			if p.AvailUs == 0 {
				p.AvailUs = availUs
			}
			return gl.ApplyBootstrap(p)
		})
	case "external_cashflow":
		return applyCtrl(a, meta.RawJSON, func(p CashFlowEventPayload) ([]ledger.JournalEntry, error) {
			je, err := gl.ApplyExternalCashFlow(ledger.CashFlowPosting{AvailUs: availUs, SleeveID: p.SleeveID, Asset: p.Asset, Delta: p.Delta, ReasonCode: "external_cashflow", Correlation: corr})
			if err != nil {
				return nil, err
			}
			return []ledger.JournalEntry{je}, a.st.addBaselineCashFlow(realm, p.Asset, p.Delta)
		})
	case "interest_settled":
		return applyCtrl(a, meta.RawJSON, func(p InterestOverridePayload) ([]ledger.JournalEntry, error) {
			return gl.ApplyInterest(ledger.InterestPosting{AvailUs: availUs, SleeveID: p.SleeveID, Asset: p.Asset, SettledOverride: &p.Amount, Correlation: corr})
		})
	case "borrow_fee_settled":
		return applyCtrl(a, meta.RawJSON, func(p BorrowFeeOverridePayload) ([]ledger.JournalEntry, error) {
			return gl.ApplyBorrowFee(ledger.BorrowFeePosting{AvailUs: availUs, SleeveID: p.SleeveID, InstrumentID: p.InstrumentID, SettledOverride: &p.Amount, Correlation: corr})
		})
	case "settlement_matured":
		return applyCtrl(a, meta.RawJSON, func(p SettlementMaturedPayload) ([]ledger.JournalEntry, error) {
			return gl.ApplySettlement(ledger.SettlementRequest{AvailUs: availUs, SleeveID: p.SleeveID, Asset: p.Asset, SettledOverride: &p.Amount, Correlation: corr})
		})
	case "isolated_collateral_adjusted":
		return applyCtrl(a, meta.RawJSON, func(p IsolatedCollateralPayload) ([]ledger.JournalEntry, error) {
			je, err := gl.ApplyIsolatedCollateral(ledger.IsolatedCollateralPosting{AvailUs: availUs, SleeveID: p.SleeveID, InstrumentID: p.InstrumentID, Delta: p.Delta, Correlation: corr})
			return wrapNonEmptyEntry(je, err)
		})
	case "insurance_clearance":
		return applyCtrl(a, meta.RawJSON, func(p InsuranceClearancePayload) ([]ledger.JournalEntry, error) {
			je, err := gl.ApplyInsuranceClearance(ledger.InsuranceClearancePosting{AvailUs: availUs, SleeveID: p.SleeveID, Asset: p.Asset, Amount: p.Amount, Correlation: corr})
			if err == nil {
				a.latchHalt(realm, HaltLiquidation)
			}
			return wrapNonEmptyEntry(je, err)
		})
	}
	return ErrUnknownRiskControlReason
}

func applyCtrl[P any](a *stepAcc, raw []byte, fn func(P) ([]ledger.JournalEntry, error)) error {
	var p P
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
	}
	entries, err := fn(p)
	if err != nil {
		return err
	}
	a.out.Journal = append(a.out.Journal, entries...)
	return nil
}

func wrapNonEmptyEntry(je ledger.JournalEntry, err error) ([]ledger.JournalEntry, error) {
	if err != nil || len(je.Lines) == 0 {
		return nil, err
	}
	return []ledger.JournalEntry{je}, nil
}

func (st *RuntimeState) dispatchRiskMeta(realm spec.Realm, meta timeline.ControlMeta, latch func(spec.Realm, HaltReasonMask)) error {
	switch meta.ReasonCode {
	case "reconcile_mark_snapshot":
		return st.applyReconcileMarks(meta.RawJSON)
	case "baseline_cashflow_adjust":
		var p BaselineCashFlowAdjustPayload
		if err := json.Unmarshal(meta.RawJSON, &p); err != nil {
			return err
		}
		return st.addBaselineCashFlow(realm, p.Asset, p.Delta)
	case "daily_rollover":
		return st.applyDailyRollover(realm, meta.RawJSON)
	case "compaction_prune":
		var p CompactionPrunePayload
		if err := json.Unmarshal(meta.RawJSON, &p); err != nil {
			return err
		}
		st.pruneHistory(p.LedgerPruneWatermarkUs)
	case "halt_triggered":
		mask := HaltReasonMask(meta.HaltReasonMask)
		if mask == 0 {
			mask = HaltManual
		}
		latch(realm, mask)
	case "daily_loss_breached":
		b := st.dailyBaselines[realm]
		b.DailyLossBreached = true
		st.dailyBaselines[realm] = b
		latch(realm, HaltDailyLoss|HaltReasonMask(meta.HaltReasonMask))
	case "venue_protocol_anomaly":
		latch(realm, HaltManual)
	case "halt_cleared":
		st.applyHaltCleared(realm, meta.ControlSource)
	}
	return nil
}

func (st *RuntimeState) applyReconcileMarks(raw []byte) error {
	var p ReconcileMarksPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	for id, mq := range p.Marks {
		st.setMark(id, 0, mq)
	}
	for k, v := range p.FX {
		st.lastFX[k] = v
	}
	return nil
}

func (st *RuntimeState) applyDailyRollover(realm spec.Realm, raw []byte) error {
	var p DailyRolloverPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	st.dailyBaselines[realm] = DailyPnLBaseline{
		RolloverDate: p.RolloverDate, RolloverTsUtcUs: p.RolloverTsUtcUs, EquityRollover: p.EquityRollover,
	}
	st.clearHaltBits(realm, HaltDailyLoss)
	return nil
}

func (st *RuntimeState) applyHaltCleared(realm spec.Realm, src uint8) {
	if src == timeline.ControlSourceReconcile {
		st.clearHaltBits(realm, HaltReconcileUnknown)
		return
	}
	delete(st.haltedRealms, realm)
	delete(st.haltReasons, realm)
	st.haltEpoch++
	if src == timeline.ControlSourceOperator {
		b := st.dailyBaselines[realm]
		b.DailyLossBreached = false
		st.dailyBaselines[realm] = b
	}
}

func (st *RuntimeState) clearHaltBits(realm spec.Realm, mask HaltReasonMask) {
	prev := st.haltReasons[realm]
	next := prev &^ mask
	if next == prev {
		return
	}
	if next == 0 {
		delete(st.haltReasons, realm)
		delete(st.haltedRealms, realm)
	} else {
		st.haltReasons[realm] = next
		st.haltedRealms[realm] = true
	}
	st.haltEpoch++
}

func (st *RuntimeState) addBaselineCashFlow(realm spec.Realm, asset spec.AssetID, delta fixed.Int128) error {
	b := st.dailyBaselines[realm]
	var rep spec.AssetID
	if v, err := st.cfg.Registry.Venue(realm.VenueID); err == nil && v.AccountBaseCurrency != "" {
		rep = v.AccountBaseCurrency
	}
	if rep == "" {
		rep = st.cfg.ReportingCurrency
	}
	rate := resolveReportingRate(st, asset, rep)
	conv, err := delta.MulDivFloor(rate, fixed.ScaleInt128)
	if err != nil {
		return err
	}
	b.NetExternalCashFlowToday, err = b.NetExternalCashFlowToday.Add(conv)
	st.dailyBaselines[realm] = b
	return err
}
