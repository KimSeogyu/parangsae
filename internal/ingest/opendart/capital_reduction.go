package opendart

import (
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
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

func paysHolders(compact string) bool {
	return containsAnyCompact(strings.ReplaceAll(compact, "유상증자", " "), "유상", "감자대가", "환급")
}

func treatsHoldersUnequally(method, reason string) bool {
	return containsAnyCompact(method, "특정", "일부", "대주주", "소액주주", "일반주주") ||
		containsAnyCompact(reason, "특정주주", "일부주주") ||
		containsAnyCompact(method+reason, "최대주주", "특수관계인", "차등", "불균등")
}

func classifyCapitalReduction(method, reason string) capitalReductionMethod {
	m := stripInlineSpaces(method)
	r := stripInlineSpaces(reason)
	both := m + r
	switch {
	case paysHolders(m), paysHolders(r), treatsHoldersUnequally(m, r):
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

func unsupportedCapitalReduction(ev CorpActionEvent, row crRow) error {
	effective := "effective date missing"
	if !ev.EffectiveDate.IsZero() {
		effective = "effective " + ev.EffectiveDate.ISO()
	}
	return fmt.Errorf("%w: rcept_no %s stock_code %s %s method %q reason %q", ErrUnsupportedCapitalReduction,
		ev.RceptNo, ev.StockCode, effective, strings.TrimSpace(row.CrMth), strings.TrimSpace(row.CrRs))
}

type shareCountChange struct {
	before, after int64
	stated        bool
}

func parseShareCountChange(before, after string) shareCountChange {
	b, okBefore := parseOpenDARTInt(before)
	a, okAfter := parseOpenDARTInt(after)
	return shareCountChange{before: b, after: a, stated: okBefore && okAfter}
}

func (s shareCountChange) changes() bool {
	return s.stated && s.before != s.after
}

func (row crRow) blanksEveryShareCount() bool {
	for _, cell := range []string{row.BfcrTisstkOstk, row.AtcrTisstkOstk, row.BfcrTisstkEstk, row.AtcrTisstkEstk} {
		if s := stripInlineSpaces(cell); s != "" && s != "-" {
			return false
		}
	}
	return true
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
