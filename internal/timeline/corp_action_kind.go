package timeline

import (
	"errors"
	"fmt"
)

type CorpActionKind uint16

const (
	CorpActionCashDividend      CorpActionKind = 101
	CorpActionStockDividend     CorpActionKind = 102
	CorpActionSplit             CorpActionKind = 103
	CorpActionReverseSplit      CorpActionKind = 104
	CorpActionSpinoff           CorpActionKind = 105
	CorpActionCapitalReduction  CorpActionKind = 106
	CorpActionRightsEntitlement CorpActionKind = 107
	CorpActionRightsExercise    CorpActionKind = 108
	CorpActionDelist            CorpActionKind = 109
	CorpActionTenderProRata     CorpActionKind = 110
	CorpActionAppraisalLock     CorpActionKind = 111
	CorpActionAppraisalSettle   CorpActionKind = 112
)

var ErrInvalidCorpActionKind = errors.New("timeline: invalid corp action kind")

func (k CorpActionKind) Valid() bool {
	return k >= CorpActionCashDividend && k <= CorpActionAppraisalSettle
}

func (k CorpActionKind) String() string {
	switch k {
	case CorpActionCashDividend:
		return "cash_dividend"
	case CorpActionStockDividend:
		return "stock_dividend"
	case CorpActionSplit:
		return "split"
	case CorpActionReverseSplit:
		return "reverse_split"
	case CorpActionSpinoff:
		return "spinoff"
	case CorpActionCapitalReduction:
		return "capital_reduction"
	case CorpActionRightsEntitlement:
		return "rights_entitlement"
	case CorpActionRightsExercise:
		return "rights_exercise"
	case CorpActionDelist:
		return "delist"
	case CorpActionTenderProRata:
		return "tender_pro_rata"
	case CorpActionAppraisalLock:
		return "appraisal_lock"
	case CorpActionAppraisalSettle:
		return "appraisal_settle"
	default:
		return ""
	}
}

func ParseCorpActionKind(raw string) (CorpActionKind, error) {
	switch raw {
	case "cash_dividend":
		return CorpActionCashDividend, nil
	case "stock_dividend":
		return CorpActionStockDividend, nil
	case "split":
		return CorpActionSplit, nil
	case "reverse_split":
		return CorpActionReverseSplit, nil
	case "spinoff":
		return CorpActionSpinoff, nil
	case "capital_reduction":
		return CorpActionCapitalReduction, nil
	case "rights_entitlement":
		return CorpActionRightsEntitlement, nil
	case "rights_exercise":
		return CorpActionRightsExercise, nil
	case "delist":
		return CorpActionDelist, nil
	case "tender_pro_rata":
		return CorpActionTenderProRata, nil
	case "appraisal_lock":
		return CorpActionAppraisalLock, nil
	case "appraisal_settle":
		return CorpActionAppraisalSettle, nil
	default:
		return 0, fmt.Errorf("%w: %q", ErrInvalidCorpActionKind, raw)
	}
}

func (k CorpActionKind) MarshalText() ([]byte, error) {
	s := k.String()
	if s == "" {
		return nil, fmt.Errorf("%w: %d", ErrInvalidCorpActionKind, k)
	}
	return []byte(s), nil
}

func (k *CorpActionKind) UnmarshalText(text []byte) error {
	parsed, err := ParseCorpActionKind(string(text))
	if err != nil {
		return err
	}
	*k = parsed
	return nil
}
