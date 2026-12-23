package execution

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
)

func wholeCash(units int64) fixed.Cash {
	return fixed.NewCash(units * fixed.Scale)
}

func krwLedgerWithUSD(t *testing.T, krw, usd int64) *ledger.Ledger {
	t.Helper()
	local := ledger.New(wholeCash(krw), ledger.AccountingFIFO)
	if usd == 0 {
		return local
	}
	if err := local.DepositCurrency(ledger.CurrencyUSD, wholeCash(usd)); err != nil {
		t.Fatal(err)
	}
	return local
}

func reconcileWithAccount(t *testing.T, local *ledger.Ledger, account AccountState) error {
	t.Helper()
	g, err := NewGuardedExecutor(&stubMultiVenuePort{mode: ModePaper, account: account}, LiveSafetyFlags{Mode: ModePaper}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return g.Reconcile(context.Background(), local, 0)
}

func TestReconcileReadsAMissingCurrencyOfAnItemizedAccountAsZero(t *testing.T) {
	usdOnly := AccountState{
		Cash:             wholeCash(10_000),
		SettledT2Cash:    wholeCash(10_000),
		HasSettledT2Cash: true,
		CurrencyCash:     map[ledger.Currency]fixed.Cash{ledger.CurrencyUSD: wholeCash(10_000)},
	}
	for _, tc := range []struct {
		name     string
		krw, usd int64
		mismatch string
	}{
		{"true balances", 0, 10_000, ""},
		{"KRW equal to the USD amount", 10_000, 10_000, "cash[KRW]"},
		{"KRW the broker does not hold", 5_000_000, 10_000, "cash[KRW]"},
		{"wrong USD", 0, 9_999, "cash[USD]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := reconcileWithAccount(t, krwLedgerWithUSD(t, tc.krw, tc.usd), usdOnly)
			if tc.mismatch == "" {
				if err != nil {
					t.Fatalf("the broker's own balances must reconcile, got %v", err)
				}
				return
			}
			if !errors.Is(err, ErrReconcileMismatch) || !strings.Contains(err.Error(), tc.mismatch) {
				t.Fatalf("expected a %s mismatch, got %v", tc.mismatch, err)
			}
		})
	}
}

func TestReconcileReadsAnAccountWithoutCurrencyItemsAsBaseCurrency(t *testing.T) {
	account := AccountState{Cash: wholeCash(3_000_000), SettledT2Cash: wholeCash(2_000_000), HasSettledT2Cash: true}
	if err := reconcileWithAccount(t, krwLedgerWithUSD(t, 2_000_000, 0), account); err != nil {
		t.Fatalf("settled KRW must reconcile, got %v", err)
	}
	if err := reconcileWithAccount(t, krwLedgerWithUSD(t, 2_000_000, 100), account); !errors.Is(err, ErrReconcileMismatch) || !strings.Contains(err.Error(), "cash[USD]") {
		t.Fatalf("expected a cash[USD] mismatch, got %v", err)
	}
}
