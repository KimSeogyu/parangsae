package ledger

import (
	"errors"
	"sort"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type Side uint8

const (
	SideBuy Side = iota + 1
	SideSell
)

type LotAccounting uint8

const (
	AccountingFIFO LotAccounting = iota + 1
	AccountingAvgCost
)

type CorpActionKind uint8

const (
	CorpSplit CorpActionKind = iota + 1
	CorpCashDividend
	CorpRightsEntitlement
	CorpRightsExercise
	CorpDelist
	CorpTenderProRata
	CorpAppraisalLock
	CorpAppraisalSettle
	CorpSpinOff
)

var (
	ErrZeroPrice               = errors.New("ledger: zero price")
	ErrZeroQty                 = errors.New("ledger: zero quantity")
	ErrZeroNotional            = errors.New("ledger: zero fill notional")
	ErrInvalidSide             = errors.New("ledger: invalid order side")
	ErrInsufficientCash        = errors.New("ledger: insufficient settled cash")
	ErrInsufficientShares      = errors.New("ledger: insufficient shares")
	ErrLotMismatch             = errors.New("ledger: FIFO tax lots out of sync with position quantity")
	ErrConservationDrift       = errors.New("ledger: accounting conservation violated")
	ErrInvalidAction           = errors.New("ledger: invalid corporate action")
	ErrInvalidAccounting       = errors.New("ledger: invalid lot accounting mode")
	ErrSharesLocked            = errors.New("ledger: shares locked for appraisal rights")
	ErrShortCorpActionConflict = errors.New("ledger: short position conflicts with corporate action")
)

func validAccounting(mode LotAccounting) bool {
	return mode == AccountingFIFO || mode == AccountingAvgCost
}

const heldSymbolsHint = 16

func appendSortedKeys[V any](keys []string, m map[string]V) []string {
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

type TaxLot struct {
	Qty            fixed.Qty
	CostPrice      fixed.Price
	CostBasisTicks int64
	AcquiredDate   timeline.Date
}

type Position struct {
	Symbol         string
	Qty            fixed.Qty
	LockedQty      fixed.Qty
	Lots           []TaxLot
	CostBasisTicks int64
}

type PendingSettlement struct {
	SettleDate timeline.Date
	Amount     fixed.Cash
	Tag        string
}

type FillEvent struct {
	Date         timeline.Date
	SettleDate   timeline.Date
	Symbol       string
	Side         Side
	Qty          fixed.Qty
	Price        fixed.Price
	Fee          fixed.Notional
	Tax          fixed.Notional
	AllowShort   bool
	LocateID     string
	BorrowFeeBps fixed.Bps
	MaturityDays int
}

type CorpAction struct {
	Date              timeline.Date
	Symbol            string
	Market            instrument.Market `json:"market,omitempty"`
	Kind              CorpActionKind
	Num               int64
	Den               int64
	CashPerShare      fixed.Price
	TaxBps            fixed.Bps `json:"tax_bps,omitempty"`
	EntitlementSymbol string
}

type Ledger struct {
	InitialCash        fixed.Cash
	Cash               fixed.Cash
	Pending            []PendingSettlement
	Positions          map[string]*Position
	ShortPositions     map[string]*ShortPosition
	RealizedPnL        fixed.Cash
	FeesPaid           fixed.Cash
	TaxesPaid          fixed.Cash
	BorrowFeesPaid     fixed.Cash
	DivCompPaid        fixed.Cash
	InterestEarned     fixed.Cash
	DividendsEarned    fixed.Cash
	Accounting         LotAccounting
	BaseCurrency       Currency
	ForeignCash        map[Currency]fixed.Cash
	PendingByCurrency  map[Currency][]PendingSettlement
	Contracts          map[string]ContractSpec
	DerivPositions     map[string]*DerivPosition
	FundingPaid        fixed.Cash
	FundingEarned      fixed.Cash
	InitialByCurrency  map[Currency]fixed.Cash
	RealizedByCurrency map[Currency]fixed.Cash
	FeesByCurrency     map[Currency]fixed.Cash
	TaxesByCurrency    map[Currency]fixed.Cash
	FundingByCurrency  map[Currency]fixed.Cash
	FXFlowByCurrency   map[Currency]fixed.Cash
}

func New(initialCash fixed.Cash, accounting LotAccounting) *Ledger {
	if accounting == 0 {
		accounting = AccountingFIFO
	}
	return &Ledger{
		InitialCash:  initialCash,
		Cash:         initialCash,
		Positions:    make(map[string]*Position),
		Accounting:   accounting,
		BaseCurrency: CurrencyKRW,
	}
}

func (l *Ledger) Clone() *Ledger {
	var pending []PendingSettlement
	if len(l.Pending) > 0 {
		pending = make([]PendingSettlement, len(l.Pending))
		copy(pending, l.Pending)
	}
	cp := &Ledger{
		InitialCash:        l.InitialCash,
		Cash:               l.Cash,
		Pending:            pending,
		Positions:          make(map[string]*Position, len(l.Positions)),
		ShortPositions:     cloneShortPositions(l.ShortPositions),
		RealizedPnL:        l.RealizedPnL,
		FeesPaid:           l.FeesPaid,
		TaxesPaid:          l.TaxesPaid,
		BorrowFeesPaid:     l.BorrowFeesPaid,
		DivCompPaid:        l.DivCompPaid,
		InterestEarned:     l.InterestEarned,
		DividendsEarned:    l.DividendsEarned,
		Accounting:         l.Accounting,
		BaseCurrency:       l.BaseCurrency,
		ForeignCash:        cloneCurrencyCashMap(l.ForeignCash),
		PendingByCurrency:  clonePendingByCurrency(l.PendingByCurrency),
		Contracts:          cloneContracts(l.Contracts),
		DerivPositions:     cloneDerivPositions(l.DerivPositions),
		FundingPaid:        l.FundingPaid,
		FundingEarned:      l.FundingEarned,
		InitialByCurrency:  cloneCurrencyCashMap(l.InitialByCurrency),
		RealizedByCurrency: cloneCurrencyCashMap(l.RealizedByCurrency),
		FeesByCurrency:     cloneCurrencyCashMap(l.FeesByCurrency),
		TaxesByCurrency:    cloneCurrencyCashMap(l.TaxesByCurrency),
		FundingByCurrency:  cloneCurrencyCashMap(l.FundingByCurrency),
		FXFlowByCurrency:   cloneCurrencyCashMap(l.FXFlowByCurrency),
	}
	for sym, pos := range l.Positions {
		var lots []TaxLot
		if len(pos.Lots) > 0 {
			lots = make([]TaxLot, len(pos.Lots))
			copy(lots, pos.Lots)
		}
		cp.Positions[sym] = &Position{
			Symbol:         pos.Symbol,
			Qty:            pos.Qty,
			LockedQty:      pos.LockedQty,
			Lots:           lots,
			CostBasisTicks: pos.CostBasisTicks,
		}
	}
	return cp
}

func (l *Ledger) restoreFrom(src *Ledger) {
	l.InitialCash = src.InitialCash
	l.Cash = src.Cash
	l.Pending = src.Pending
	l.Positions = src.Positions
	l.ShortPositions = src.ShortPositions
	l.RealizedPnL = src.RealizedPnL
	l.FeesPaid = src.FeesPaid
	l.TaxesPaid = src.TaxesPaid
	l.BorrowFeesPaid = src.BorrowFeesPaid
	l.DivCompPaid = src.DivCompPaid
	l.InterestEarned = src.InterestEarned
	l.DividendsEarned = src.DividendsEarned
	l.Accounting = src.Accounting
	l.BaseCurrency = src.BaseCurrency
	l.ForeignCash = src.ForeignCash
	l.PendingByCurrency = src.PendingByCurrency
	l.Contracts = src.Contracts
	l.DerivPositions = src.DerivPositions
	l.FundingPaid = src.FundingPaid
	l.FundingEarned = src.FundingEarned
	l.InitialByCurrency = src.InitialByCurrency
	l.RealizedByCurrency = src.RealizedByCurrency
	l.FeesByCurrency = src.FeesByCurrency
	l.TaxesByCurrency = src.TaxesByCurrency
	l.FundingByCurrency = src.FundingByCurrency
	l.FXFlowByCurrency = src.FXFlowByCurrency
}

func (l *Ledger) UnlockedQty(symbol string) fixed.Qty {
	pos := l.Positions[symbol]
	if pos == nil || pos.Qty.IsZero() {
		return fixed.Qty{}
	}
	u := pos.Qty.Ticks() - pos.LockedQty.Ticks()
	if u <= 0 {
		return fixed.Qty{}
	}
	q, err := fixed.NewQty(u)
	if err != nil {
		return fixed.Qty{}
	}
	return q
}

func (l *Ledger) PendingCash() (fixed.Cash, error) {
	var sum int64
	for _, p := range l.Pending {
		var err error
		sum, err = fixed.CheckedAdd(sum, p.Amount.Ticks())
		if err != nil {
			return fixed.Cash{}, err
		}
	}
	return fixed.NewCash(sum), nil
}

func (l *Ledger) SettlePending(date timeline.Date) error {
	hasDue := false
	for _, p := range l.Pending {
		if !p.SettleDate.After(date) {
			hasDue = true
			break
		}
	}
	if !hasDue {
		return nil
	}
	cash := l.Cash
	var remaining []PendingSettlement
	for _, p := range l.Pending {
		if p.SettleDate.After(date) {
			remaining = append(remaining, p)
			continue
		}
		nextCash, err := cash.Add(p.Amount)
		if err != nil {
			return err
		}
		cash = nextCash
	}
	l.Cash = cash
	l.Pending = remaining
	return nil
}
