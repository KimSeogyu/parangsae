package ledger

import "github.com/KimSeogyu/parangsae/internal/fixed"

func validCorpActionRatio(num, den int64, allowEqual bool) bool {
	if num <= 0 || den <= 0 {
		return false
	}
	if allowEqual {
		return num <= den
	}
	return num < den
}

func validCashDividend(act CorpAction) bool {
	return act.CashPerShare.Ticks() > 0 && act.Num == 0 && act.Den == 0 && act.EntitlementSymbol == "" && act.TaxBps.Int64() == 0
}

func validSplit(act CorpAction) bool {
	return act.Num > 0 && act.Den > 0 && act.CashPerShare.Ticks() >= 0 && act.EntitlementSymbol == "" && act.TaxBps.Int64() == 0
}

func validRightsEntitlement(act CorpAction) bool {
	return act.Num > 0 && act.Den > 0 && act.EntitlementSymbol != "" && act.EntitlementSymbol != act.Symbol && act.CashPerShare.Ticks() >= 0 && act.TaxBps.Int64() == 0
}

func validRightsExercise(act CorpAction) bool {
	return act.EntitlementSymbol != "" && act.EntitlementSymbol != act.Symbol && act.Num > 0 && act.Den > 0 && act.CashPerShare.Ticks() > 0 && act.TaxBps.Int64() == 0
}

func validDelist(act CorpAction) bool {
	return act.CashPerShare.Ticks() >= 0 && act.Num == 0 && act.Den == 0 && act.EntitlementSymbol == "" && act.TaxBps.Int64() == 0
}

func validTenderProRata(act CorpAction) bool {
	return validCorpActionRatio(act.Num, act.Den, true) && act.CashPerShare.Ticks() > 0 && act.EntitlementSymbol == "" && act.TaxBps.Int64() >= 0 && act.TaxBps.Int64() <= fixed.BpsDenom
}

func validAppraisalLock(act CorpAction) bool {
	return validCorpActionRatio(act.Num, act.Den, true) && act.EntitlementSymbol == "" && act.TaxBps.Int64() == 0
}

func validAppraisalSettle(act CorpAction) bool {
	if act.CashPerShare.Ticks() <= 0 || act.EntitlementSymbol != "" || act.TaxBps.Int64() < 0 || act.TaxBps.Int64() > fixed.BpsDenom {
		return false
	}
	return (act.Num == 0 && act.Den == 0) || validCorpActionRatio(act.Num, act.Den, true)
}

func validSpinOff(act CorpAction) bool {
	return act.EntitlementSymbol != "" && act.EntitlementSymbol != act.Symbol && validCorpActionRatio(act.Num, act.Den, false) && act.CashPerShare.Ticks() == 0 && act.TaxBps.Int64() == 0
}

var corpActionValidators = map[CorpActionKind]func(CorpAction) bool{
	CorpCashDividend:      validCashDividend,
	CorpSplit:             validSplit,
	CorpRightsEntitlement: validRightsEntitlement,
	CorpRightsExercise:    validRightsExercise,
	CorpDelist:            validDelist,
	CorpTenderProRata:     validTenderProRata,
	CorpAppraisalLock:     validAppraisalLock,
	CorpAppraisalSettle:   validAppraisalSettle,
	CorpSpinOff:           validSpinOff,
}

func validateCorpAction(act CorpAction) error {
	if act.Symbol == "" {
		return ErrInvalidAction
	}
	fn, ok := corpActionValidators[act.Kind]
	if !ok || !fn(act) {
		return ErrInvalidAction
	}
	return nil
}

func isLongOnlyCorpAction(kind CorpActionKind) bool {
	return kind == CorpTenderProRata || kind == CorpAppraisalLock || kind == CorpAppraisalSettle || kind == CorpSpinOff
}
