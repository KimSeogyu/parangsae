package execution

import (
	"fmt"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func hasMultiCurrencyCash(local *ledger.Ledger, remote AccountState) bool {
	return len(remote.CurrencyCash) > 0 || len(local.ForeignCash) > 0 || len(local.PendingByCurrency) > 0
}

func collectCashCurrencies(local *ledger.Ledger, remote AccountState, baseCcy ledger.Currency) []ledger.Currency {
	seen := map[ledger.Currency]bool{baseCcy: true}
	for c := range local.ForeignCash {
		seen[c] = true
	}
	for c := range local.PendingByCurrency {
		seen[c] = true
	}
	for c := range remote.CurrencyCash {
		seen[c] = true
	}
	out := make([]ledger.Currency, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func remoteCurrencyCashTicks(remote AccountState, ccy, baseCcy ledger.Currency) int64 {
	if len(remote.CurrencyCash) > 0 {
		return remote.CurrencyCash[ccy].Ticks()
	}
	if ccy != baseCcy {
		return 0
	}
	if remote.HasSettledT2Cash {
		return remote.SettledT2Cash.Ticks()
	}
	return remote.Cash.Ticks()
}

func reconcileMultiCashDiff(local *ledger.Ledger, remote AccountState, tolerance int64) (string, error) {
	baseCcy := local.BaseCurrency
	if baseCcy == "" {
		baseCcy = ledger.CurrencyKRW
	}
	for _, ccy := range collectCashCurrencies(local, remote, baseCcy) {
		pending, err := local.PendingCashOf(ccy)
		if err != nil {
			return "", err
		}
		localTotal, err := fixed.CheckedAdd(local.CashOf(ccy).Ticks(), pending.Ticks())
		if err != nil {
			return "", err
		}
		remoteTicks := remoteCurrencyCashTicks(remote, ccy, baseCcy)
		diff, err := fixed.CheckedSub(localTotal, remoteTicks)
		if err != nil {
			return "", err
		}
		if diff < 0 {
			diff = -diff
		}
		if diff > tolerance {
			return fmt.Sprintf("cash[%s] local=%d remote=%d", ccy, localTotal, remoteTicks), nil
		}
	}
	return "", nil
}

func hasSignedOrMultiPositions(local *ledger.Ledger, remote AccountState) bool {
	return len(remote.SignedPositions) > 0 || len(local.ShortPositions) > 0 || len(local.DerivPositions) > 0
}

func collectPositionSymbols(local *ledger.Ledger, remote AccountState) []string {
	seen := make(map[string]bool)
	for s := range local.Positions {
		seen[s] = true
	}
	for s := range local.ShortPositions {
		seen[s] = true
	}
	for s := range local.DerivPositions {
		seen[s] = true
	}
	for s := range remote.Positions {
		seen[s] = true
	}
	for s := range remote.SignedPositions {
		seen[s] = true
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func localNetPositionTicks(local *ledger.Ledger, sym string) (int64, error) {
	var total int64
	if pos := local.Positions[sym]; pos != nil {
		total = pos.Qty.Ticks()
	}
	if sp := local.ShortPositions[sym]; sp != nil {
		var err error
		if total, err = fixed.CheckedSub(total, sp.Qty.Ticks()); err != nil {
			return 0, err
		}
	}
	if dpos := local.DerivPositions[sym]; dpos != nil {
		var err error
		if total, err = fixed.CheckedAdd(total, dpos.SignedQty.Ticks()); err != nil {
			return 0, err
		}
	}
	return total, nil
}

func remoteNetPositionTicks(remote AccountState, sym string) (int64, string) {
	sp, hasSigned := remote.SignedPositions[sym]
	lp, hasUnsigned := remote.Positions[sym]
	if hasSigned && hasUnsigned && sp.Ticks() != lp.Ticks() {
		return 0, fmt.Sprintf("%s ambiguous remote position signed=%d unsigned=%d", sym, sp.Ticks(), lp.Ticks())
	}
	if hasSigned {
		return sp.Ticks(), ""
	}
	if hasUnsigned {
		return lp.Ticks(), ""
	}
	return 0, ""
}

func reconcileSignedPositions(local *ledger.Ledger, remote AccountState) string {
	for _, sym := range collectPositionSymbols(local, remote) {
		localQty, err := localNetPositionTicks(local, sym)
		if err != nil {
			return fmt.Sprintf("%s local position overflow: %v", sym, err)
		}
		remoteQty, reason := remoteNetPositionTicks(remote, sym)
		if reason != "" {
			return reason
		}
		if localQty != remoteQty {
			return fmt.Sprintf("%s qty local=%d remote=%d", sym, localQty, remoteQty)
		}
	}
	return ""
}
