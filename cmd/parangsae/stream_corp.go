package main

import (
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var corpActionKindNames = map[ledger.CorpActionKind]string{
	ledger.CorpSplit:             "SPLIT",
	ledger.CorpCashDividend:      "CASH_DIVIDEND",
	ledger.CorpRightsEntitlement: "RIGHTS_ENTITLEMENT",
	ledger.CorpRightsExercise:    "RIGHTS_EXERCISE",
	ledger.CorpDelist:            "DELIST",
	ledger.CorpTenderProRata:     "TENDER_PRO_RATA",
	ledger.CorpAppraisalLock:     "APPRAISAL_LOCK",
	ledger.CorpAppraisalSettle:   "APPRAISAL_SETTLE",
	ledger.CorpSpinOff:           "SPIN_OFF",
}

func corpActionToStreamRecord(act ledger.CorpAction, market instrument.Market) (StreamRecord, error) {
	var mktStr string
	if market != 0 {
		s, err := FormatMarket(market)
		if err != nil {
			return StreamRecord{}, err
		}
		mktStr = s
	}
	actionKind, ok := corpActionKindNames[act.Kind]
	if !ok {
		return StreamRecord{}, fmt.Errorf("%w: %d", ledger.ErrInvalidAction, act.Kind)
	}
	openUs := act.Date.KSTMarketOpenMicros()
	if market == instrument.MarketUS {
		openUs = act.Date.USMarketOpenMicros()
	}
	return StreamRecord{
		Kind:        "corp_action",
		Date:        act.Date,
		EventTs:     timeline.NewEventTs(openUs),
		AvailableTs: timeline.NewAvailableTs(openUs),
		ReceivedTs:  timeline.NewReceivedTs(openUs),
		Symbol:      act.Symbol,
		Market:      mktStr,
		CorpAction: &StreamCorpAction{
			ActionKind:        actionKind,
			Num:               act.Num,
			Den:               act.Den,
			CashPerShare:      act.CashPerShare,
			TaxBps:            act.TaxBps,
			EntitlementSymbol: act.EntitlementSymbol,
		},
	}, nil
}

func validSplitParams(ca *StreamCorpAction) bool {
	return ca.Num > 0 && ca.Den > 0 && ca.CashPerShare.Ticks() >= 0 && ca.EntitlementSymbol == "" && ca.TaxBps.Int64() == 0
}

func validNoRatioCashAction(ca *StreamCorpAction, requirePositive bool) bool {
	cashOK := ca.CashPerShare.Ticks() >= 0
	if requirePositive {
		cashOK = ca.CashPerShare.Ticks() > 0
	}
	return cashOK && ca.Num == 0 && ca.Den == 0 && ca.EntitlementSymbol == "" && ca.TaxBps.Int64() == 0
}

func validBoundedRatio(ca *StreamCorpAction) bool {
	return ca.Num > 0 && ca.Den > 0 && ca.Num <= ca.Den
}

func validBpsRange(b fixed.Bps) bool {
	return b.Int64() >= 0 && b.Int64() <= fixed.BpsDenom
}

func validTenderOrAppraisal(ca *StreamCorpAction) (ledger.CorpActionKind, bool, bool) {
	switch ca.ActionKind {
	case "TENDER_PRO_RATA":
		ok := validBoundedRatio(ca) && ca.CashPerShare.Ticks() > 0 && ca.EntitlementSymbol == "" && validBpsRange(ca.TaxBps)
		return ledger.CorpTenderProRata, ok, true
	case "APPRAISAL_LOCK":
		ok := validBoundedRatio(ca) && ca.EntitlementSymbol == "" && ca.TaxBps.Int64() == 0
		return ledger.CorpAppraisalLock, ok, true
	case "APPRAISAL_SETTLE":
		ratioOK := (ca.Num == 0 && ca.Den == 0) || validBoundedRatio(ca)
		ok := ca.CashPerShare.Ticks() > 0 && ca.EntitlementSymbol == "" && validBpsRange(ca.TaxBps) && ratioOK
		return ledger.CorpAppraisalSettle, ok, true
	default:
		return 0, false, false
	}
}

func validateCorpActionParams(sym string, ca *StreamCorpAction) (ledger.CorpActionKind, error) {
	if ca.Provenance != "" && ca.Provenance != derivedCorpActionProvenance {
		return 0, fmt.Errorf("%w: unknown provenance %q", ledger.ErrInvalidAction, ca.Provenance)
	}
	switch ca.ActionKind {
	case "SPLIT":
		return ledger.CorpSplit, requireBool(validSplitParams(ca), "SPLIT")
	case "CASH_DIVIDEND":
		return ledger.CorpCashDividend, requireBool(validNoRatioCashAction(ca, true), "CASH_DIVIDEND")
	case "DELIST":
		return ledger.CorpDelist, requireBool(validNoRatioCashAction(ca, false), "DELIST")
	}
	if kind, ok, handled := validTenderOrAppraisal(ca); handled {
		return kind, requireBool(ok, ca.ActionKind)
	}
	return validateEntitlementCorpAction(sym, ca)
}

func entitlementActionValid(sym string, ca *StreamCorpAction) (ledger.CorpActionKind, bool, bool) {
	if ca.EntitlementSymbol == sym || ca.TaxBps.Int64() != 0 || ca.Num <= 0 || ca.Den <= 0 {
		return 0, false, true
	}
	switch ca.ActionKind {
	case "RIGHTS_ENTITLEMENT":
		return ledger.CorpRightsEntitlement, ca.CashPerShare.Ticks() >= 0, true
	case "RIGHTS_EXERCISE":
		return ledger.CorpRightsExercise, ca.CashPerShare.Ticks() > 0, true
	case "SPIN_OFF":
		return ledger.CorpSpinOff, ca.Num < ca.Den && ca.CashPerShare.Ticks() == 0, true
	default:
		return 0, false, false
	}
}

func validateEntitlementCorpAction(sym string, ca *StreamCorpAction) (ledger.CorpActionKind, error) {
	kind, ok, known := entitlementActionValid(sym, ca)
	if !known {
		return 0, fmt.Errorf("%w: unknown action_kind %q", ledger.ErrInvalidAction, ca.ActionKind)
	}
	if !ok {
		return 0, fmt.Errorf("%w: invalid %s parameters", ledger.ErrInvalidAction, ca.ActionKind)
	}
	if err := validateStreamSymbol(ca.EntitlementSymbol); err != nil {
		return 0, fmt.Errorf("%w: invalid entitlement_symbol %q", ledger.ErrInvalidAction, ca.EntitlementSymbol)
	}
	return kind, nil
}

func requireBool(ok bool, kind string) error {
	if !ok {
		return fmt.Errorf("%w: invalid %s parameters", ledger.ErrInvalidAction, kind)
	}
	return nil
}
