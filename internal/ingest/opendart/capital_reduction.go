package opendart

import (
	"errors"
	"fmt"
	"strings"

	"parangsae/internal/instrument"
	"parangsae/internal/timeline"
)

var ErrUnsupportedCapitalReduction = errors.New("opendart: capital reduction holders cannot be modeled as a share split")

type capitalReductionMethod uint8

const (
	reductionProportional capitalReductionMethod = iota + 1
	reductionTreasuryCancellation
	reductionUnsupported
)

func cancelsTreasuryShares(compact string) bool {
	return (strings.Contains(compact, "자기주식") || strings.Contains(compact, "자사주")) && strings.Contains(compact, "소각")
}

func containsAnyCompact(compact string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(compact, n) {
			return true
		}
	}
	return false
}

func classifyCapitalReduction(method, reason string) capitalReductionMethod {
	m := stripInlineSpaces(method)
	r := stripInlineSpaces(reason)
	both := m + r
	switch {
	case containsAnyCompact(both, "유상", "감자대가", "환급"):
		return reductionUnsupported
	case containsAnyCompact(both, "최대주주", "특수관계인", "특정", "일부", "차등", "불균등"):
		return reductionUnsupported
	case cancelsTreasuryShares(m) || cancelsTreasuryShares(r):
		if containsAnyCompact(both, "병합", "균등", "무상감자") {
			return reductionUnsupported
		}
		return reductionTreasuryCancellation
	case strings.Contains(both, "소각"):
		return reductionUnsupported
	case m == "" && r == "":
		return reductionProportional
	case m == "":
		return reductionUnsupported
	case strings.Contains(both, "병합") || (strings.Contains(both, "균등") && strings.Contains(both, "무상")):
		return reductionProportional
	default:
		return reductionUnsupported
	}
}

func screenCapitalReduction(rceptNo string, row crRow) (bool, error) {
	switch classifyCapitalReduction(row.CrMth, row.CrRs) {
	case reductionTreasuryCancellation:
		return true, nil
	case reductionUnsupported:
		beforeShares, okBefore := parseOpenDARTInt(row.BfcrTisstkOstk)
		afterShares, okAfter := parseOpenDARTInt(row.AtcrTisstkOstk)
		if okBefore && okAfter && beforeShares != afterShares {
			return false, fmt.Errorf("%w: rcept_no %s method %q reason %q", ErrUnsupportedCapitalReduction, rceptNo, strings.TrimSpace(row.CrMth), strings.TrimSpace(row.CrRs))
		}
	}
	return false, nil
}

func capitalReductionEffectiveDate(row crRow) (timeline.Date, bool) {
	if relisted, ok := parseOpenDARTDate(row.CrscNstklstprd); ok {
		return relisted, true
	}
	recordDate, ok := parseOpenDARTDate(row.CrStd)
	if !ok {
		return timeline.Date{}, false
	}
	return instrument.NextOrSameKRXTradingDay(recordDate), true
}
