package execution

import (
	"context"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type OrderEntry struct {
	ClientOrderID  string
	IntentID       string
	Attempt        int
	Symbol         string
	Market         instrument.Market
	Side           ledger.Side
	Type           OrderType
	TIF            TimeInForce
	OrderQty       fixed.Qty
	FilledQty      fixed.Qty
	FilledNotional fixed.Notional
	AvgFillPrice   fixed.Price
	LimitPrice     fixed.Price
	StopPrice      fixed.Price
	RefPrice       fixed.Price
	ExpectedPrice  fixed.Price
	ExpectedCost   fixed.Notional
	ReduceOnly     bool
	LocateID       string
	ApprovalEpoch  uint64
	State          OrderState
	Sent           bool
	Acked          bool
	CancelReq      bool
	BrokerOrgNo    string
	BrokerOrderID  string
	SentAtMicros   timeline.UtcMicros
}

type LiveSafetyFlags struct {
	Mode                       Mode
	ConfirmLive                bool
	MaxOrderKRW                fixed.Notional
	MaxDailyLossKRW            fixed.Notional
	BaseCurrency               ledger.Currency
	MaxOrderNotionalByCurrency map[ledger.Currency]fixed.Notional
	FXRatesToBase              map[ledger.Currency]fixed.Price
	StrategyName               string
	Receipt                    *VerifiedReceipt
	AllowUnverified            bool
}

func hasPositiveCurrencyCap(caps map[ledger.Currency]fixed.Notional) bool {
	for _, v := range caps {
		if v.Ticks() > 0 {
			return true
		}
	}
	return false
}

func validateCurrencyFlags(f LiveSafetyFlags) error {
	if f.BaseCurrency != "" && !ledger.ValidCurrency(f.BaseCurrency) {
		return fmt.Errorf("%w: invalid base currency %q", ErrUnsafeLiveFlags, f.BaseCurrency)
	}
	for ccy, capVal := range f.MaxOrderNotionalByCurrency {
		if !ledger.ValidCurrency(ccy) || capVal.Ticks() < 0 {
			return fmt.Errorf("%w: invalid currency notional cap for %q", ErrUnsafeLiveFlags, ccy)
		}
	}
	for ccy, rate := range f.FXRatesToBase {
		if !ledger.ValidCurrency(ccy) || rate.Ticks() < 0 {
			return fmt.Errorf("%w: invalid FX rate for %q", ErrUnsafeLiveFlags, ccy)
		}
	}
	return nil
}

func (f LiveSafetyFlags) Validate() error {
	if err := validateCurrencyFlags(f); err != nil {
		return err
	}
	switch f.Mode {
	case ModeBacktest, ModePaper:
		return nil
	case ModeLive:
		return f.validateLive()
	default:
		return fmt.Errorf("%w: mode unset", ErrUnsafeLiveFlags)
	}
}

func (f LiveSafetyFlags) validateLive() error {
	if !f.ConfirmLive {
		return fmt.Errorf("%w: --confirm-live required", ErrUnsafeLiveFlags)
	}
	if f.MaxOrderKRW.Ticks() <= 0 && !hasPositiveCurrencyCap(f.MaxOrderNotionalByCurrency) {
		return fmt.Errorf("%w: positive --max-order-krw required", ErrUnsafeLiveFlags)
	}
	if f.MaxDailyLossKRW.Ticks() <= 0 {
		return fmt.Errorf("%w: positive --max-daily-loss-krw required", ErrUnsafeLiveFlags)
	}
	strat := strings.TrimSpace(f.StrategyName)
	if strat == "" || f.StrategyName != strat {
		return fmt.Errorf("%w: non-empty trimmed StrategyName required", ErrUnsafeLiveFlags)
	}
	if f.AllowUnverified {
		return nil
	}
	if f.Receipt == nil || !f.Receipt.IsVerified() || !isLowerHex64(f.Receipt.SHA256) {
		return fmt.Errorf("%w: %w", ErrUnsafeLiveFlags, ErrInvalidReceipt)
	}
	if err := checkVerifiedReceiptFields(*f.Receipt, strat); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsafeLiveFlags, err)
	}
	return nil
}

type OrderRequest struct {
	ClientOrderID string
	IntentID      string
	ApprovalEpoch uint64
	Symbol        string
	Market        instrument.Market
	Side          ledger.Side
	Type          OrderType
	TIF           TimeInForce
	Qty           fixed.Qty
	LimitPrice    fixed.Price
	StopPrice     fixed.Price
	ExpectedPrice fixed.Price
	ExpectedCost  fixed.Notional
	DecisionTime  timeline.DecisionTime
	Date          timeline.Date
	ReduceOnly    bool
	LocateID      string
	QuoteCurrency ledger.Currency
	FXRateToBase  fixed.Price
}

type OrderReport struct {
	ClientOrderID   string
	BrokerOrgNo     string
	BrokerOrderID   string
	State           OrderState
	FilledQty       fixed.Qty
	AvgFillPrice    fixed.Price
	CumFillNotional fixed.Notional
	Fee             fixed.Notional
	Tax             fixed.Notional
	RejectReason    string
	Timestamp       timeline.UtcMicros
}

type OpenBrokerOrder struct {
	BrokerOrgNo   string
	BrokerOrderID string
	Symbol        string
	Side          ledger.Side
	OrderQty      fixed.Qty
	FilledQty     fixed.Qty
	RemainingQty  fixed.Qty
}

type AccountState struct {
	Cash             fixed.Cash
	SettledT2Cash    fixed.Cash
	HasSettledT2Cash bool
	CurrencyCash     map[ledger.Currency]fixed.Cash
	Positions        map[string]fixed.Qty
	SignedPositions  map[string]fixed.SignedQty
	OpenOrders       []OpenBrokerOrder
}

type CancelRequest struct {
	ClientOrderID string
	BrokerOrgNo   string
	BrokerOrderID string
	Symbol        string
	Date          timeline.Date
}

type FillDelta struct {
	ClientOrderID string
	IntentID      string
	Symbol        string
	Market        instrument.Market
	Side          ledger.Side
	DeltaQty      fixed.Qty
	DeltaNotional fixed.Notional
	CumFilledQty  fixed.Qty
	FillPrice     fixed.Price
	State         OrderState
}

type UnattributedOrderQuery struct {
	ClientOrderID         string
	Symbol                string
	Side                  ledger.Side
	OrderQty              fixed.Qty
	SentAtMicros          timeline.UtcMicros
	Date                  timeline.Date
	ExcludeBrokerOrderIDs map[string]bool
}

type UnattributedOrderPort interface {
	QueryUnattributedOrder(ctx context.Context, q UnattributedOrderQuery) (OrderReport, error)
}

type OrderValidator interface {
	ValidateOrder(req OrderRequest) error
}

type ResidualRecord struct {
	ClientOrderID  string `json:"client_order_id"`
	Symbol         string `json:"symbol"`
	Side           uint8  `json:"side"`
	ExpectedTicks  int64  `json:"expected_ticks"`
	ActualTicks    int64  `json:"actual_ticks"`
	PriceDiffTicks int64  `json:"price_diff_ticks"`
	ExpectedCost   int64  `json:"expected_cost_ticks"`
	ActualCost     int64  `json:"actual_cost_ticks"`
	CostDiffTicks  int64  `json:"cost_diff_ticks"`
}

type QueryOrderRequest struct {
	ClientOrderID string
	BrokerOrgNo   string
	BrokerOrderID string
	Date          timeline.Date
}

type ExecutionPort interface {
	Mode() Mode
	SubmitOrder(ctx context.Context, req OrderRequest) (OrderReport, error)
	CancelOrder(ctx context.Context, req CancelRequest) (OrderReport, error)
	QueryOrder(ctx context.Context, req QueryOrderRequest) (OrderReport, error)
	FetchAccountState(ctx context.Context) (AccountState, error)
}

type WALRecord struct {
	Kind               string             `json:"kind"`
	Venue              string             `json:"venue,omitempty"`
	TimestampUs        timeline.UtcMicros `json:"ts_us,omitempty"`
	Date               string             `json:"date,omitempty"`
	ClientOrderID      string             `json:"client_order_id,omitempty"`
	IntentID           string             `json:"intent_id,omitempty"`
	Attempt            int                `json:"attempt,omitempty"`
	Symbol             string             `json:"symbol,omitempty"`
	Market             instrument.Market  `json:"market,omitempty"`
	Side               ledger.Side        `json:"side,omitempty"`
	OrderType          OrderType          `json:"order_type,omitempty"`
	TIF                TimeInForce        `json:"tif,omitempty"`
	ReduceOnly         bool               `json:"reduce_only,omitempty"`
	LocateID           string             `json:"locate_id,omitempty"`
	ApprovalEpoch      uint64             `json:"approval_epoch,omitempty"`
	State              OrderState         `json:"state,omitempty"`
	Sent               bool               `json:"sent,omitempty"`
	Acked              bool               `json:"acked,omitempty"`
	OrderQtyTicks      int64              `json:"order_qty_ticks,omitempty"`
	FillQtyTicks       int64              `json:"fill_qty_ticks,omitempty"`
	FillNotionalTicks  int64              `json:"fill_notional_ticks,omitempty"`
	AvgFillPriceTicks  int64              `json:"avg_fill_price_ticks,omitempty"`
	LimitPriceTicks    int64              `json:"limit_price_ticks,omitempty"`
	StopPriceTicks     int64              `json:"stop_price_ticks,omitempty"`
	PriceTicks         int64              `json:"price_ticks,omitempty"`
	ExpectedPriceTicks int64              `json:"expected_price_ticks,omitempty"`
	ExpectedCostTicks  int64              `json:"expected_cost_ticks,omitempty"`
	BrokerOrgNo        string             `json:"broker_org_no,omitempty"`
	BrokerOrderID      string             `json:"broker_order_id,omitempty"`
	LossTicks          int64              `json:"loss_ticks,omitempty"`
	HaltEpoch          uint64             `json:"halt_epoch,omitempty"`
	Reason             string             `json:"reason,omitempty"`
}
