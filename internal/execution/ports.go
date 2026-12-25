package execution

import (
	"context"
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	ErrOrderNotFound  = errors.New("execution: order not found on venue")
	ErrOrderRejected  = errors.New("execution: order rejected by venue")
	ErrCancelRejected = errors.New("execution: cancel rejected by venue")
	ErrUsage          = errors.New("execution: invalid usage or precondition")
	ErrDiskFull       = errors.New("execution: insufficient free disk space")
	ErrCorruptWAL     = errors.New("execution: corrupt write-ahead log")
)

type VenueRejectError struct {
	Code    string
	Message string
	Base    error
}

func (e *VenueRejectError) Error() string {
	if e == nil {
		return ""
	}
	base := ErrOrderRejected
	if e.Base != nil {
		base = e.Base
	}
	return fmt.Sprintf("%v [%s]: %s", base, e.Code, e.Message)
}

func (e *VenueRejectError) Unwrap() error {
	if e == nil || e.Base == nil {
		return ErrOrderRejected
	}
	return e.Base
}

func UsageError(msg string) error {
	return fmt.Errorf("%w: %s", ErrUsage, msg)
}

func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	if errors.Is(err, ErrUsage) || errors.Is(err, forward.ErrInvalidReceipt) ||
		errors.Is(err, forward.ErrCodeVersionMismatch) || errors.Is(err, forward.ErrCheckpointMismatch) ||
		errors.Is(err, forward.ErrUnknownKeyID) || errors.Is(err, forward.ErrRevokedKey) ||
		errors.Is(err, forward.ErrEmptyKeyring) {
		return 2
	}
	return 1
}

type SubmitOrderReq struct {
	Realm          spec.Realm
	ClientOrderID  string
	InstrumentID   spec.InstrumentID
	Side           spec.Side
	OrderType      spec.OrderType
	TIF            spec.TimeInForce
	Qty            fixed.Int128
	LimitPrice     fixed.Int128
	StopPrice      fixed.Int128
	MarkPrice      fixed.Int128
	MaxSlippageBps fixed.Bps
	ReduceOnly     bool
	LocateID       string
	Nonce          uint64
	ExpiresAfterMs uint64
}

type SubmitOrderResp struct {
	VenueOrderID string
	AcceptedAtUs int64
}

type CancelOrderReq struct {
	Realm         spec.Realm
	InstrumentID  spec.InstrumentID
	ClientOrderID string
	VenueOrderID  string
	Nonce         uint64
}

type QueryOrderReq struct {
	InstrumentID  spec.InstrumentID
	ClientOrderID string
	VenueOrderID  string
	SubmittedAtUs int64
}

type FillReport struct {
	VenueFillID  string
	Qty          fixed.Int128
	Price        fixed.Int128
	Fee          fixed.Int128
	Tax          fixed.Int128
	FeeAsset     spec.AssetID
	ExecutedAtUs int64
}

type OrderStatusReport struct {
	ClientOrderID string
	VenueOrderID  string
	InstrumentID  spec.InstrumentID
	Side          spec.Side
	OrderType     spec.OrderType
	State         spec.OrderState
	Qty           fixed.Int128
	LimitPrice    fixed.Int128
	FilledQty     fixed.Int128
	AvgFillPrice  fixed.Int128
	Fee           fixed.Int128
	Tax           fixed.Int128
	FeeAsset      spec.AssetID
	Fills         []FillReport
	CancelReason  string
	CreatedAtUs   int64
	UpdatedAtUs   int64
}

type VenuePositionReport struct {
	InstrumentID   spec.InstrumentID
	SignedQty      fixed.Int128
	EntryPrice     fixed.Int128
	MarkPrice      fixed.Int128
	MarginMode     spec.MarginMode
	InitialMargin  fixed.Int128
	IsolatedLocked fixed.Int128
}

type MarkReport struct {
	Price              fixed.Int128
	BidPrice           fixed.Int128
	AskPrice           fixed.Int128
	IndexPrice         fixed.Int128
	UnderlyingRefClose fixed.Int128
	TsUtcUs            int64
	HasBid             bool
	HasAsk             bool
}

type FXReport struct {
	Rate    fixed.Int128
	TsUtcUs int64
}

type AccountBalanceReport struct {
	Cash           map[spec.AssetID]fixed.Int128
	Unsettled      map[spec.AssetID]fixed.Int128
	ProjectedTotal map[spec.AssetID]fixed.Int128
	Marks          map[spec.InstrumentID]MarkReport
	FX             map[string]FXReport
}

type DowntimeLedgerEvent struct {
	VenueEventID string
	EventKind    string
	InstrumentID spec.InstrumentID
	Asset        spec.AssetID
	Amount       fixed.Int128
	AvailUs      int64
	PayloadJSON  []byte
}

type VenueMetaSnapshot struct {
	Listings map[spec.InstrumentID]spec.ListingSpec
	Tradable map[spec.InstrumentID]bool
}

type SignedTx struct {
	ClientOrderID  string
	Nonce          uint64
	ExpiresAfterMs uint64
	RawPayload     []byte
}

type AlertEvent struct {
	Severity     string                   `json:"severity"`
	Code         string                   `json:"code"`
	Message      string                   `json:"message"`
	Realm        spec.Realm               `json:"realm"`
	HedgeGroupID string                   `json:"hedge_group_id,omitempty"`
	AvailUs      int64                    `json:"avail_us"`
	Correlation  spec.CorrelationEnvelope `json:"correlation"`
}

type ExecutionPort interface {
	FetchVenueMeta(ctx context.Context, ids []spec.InstrumentID) (VenueMetaSnapshot, error)
	SubmitOrder(ctx context.Context, req SubmitOrderReq) (SubmitOrderResp, error)
	CancelOrder(ctx context.Context, req CancelOrderReq) error
	QueryOrder(ctx context.Context, req QueryOrderReq) (OrderStatusReport, error)
	QueryOpenOrders(ctx context.Context, ids []spec.InstrumentID) ([]OrderStatusReport, error)
	QueryUnattributedOrders(ctx context.Context, fromUs, toUs int64) ([]OrderStatusReport, error)
	QueryAccountState(ctx context.Context, ids []spec.InstrumentID) (AccountBalanceReport, []VenuePositionReport, error)
	QueryDowntimeLedgerEvents(ctx context.Context, fromUs, toUs int64) ([]DowntimeLedgerEvent, error)
}

type FeedEvent struct {
	InstrumentID spec.InstrumentID
	Board        spec.Board
	Fact         timeline.Fact
}

type FeedEventSource interface {
	BackfillRange(ctx context.Context, fromByInstrumentKind map[spec.InstrumentID]map[timeline.FactKind]int64, toUs int64) ([]FeedEvent, error)
	Stream(ctx context.Context) (<-chan FeedEvent, <-chan error)
}

type ScheduleCancelPort interface {
	ScheduleCancel(ctx context.Context, ids []spec.InstrumentID, countdownMs int64) error
}

type ServerTimePort interface {
	ServerTimeMs(ctx context.Context) (int64, error)
}

type SignedOrderPort interface {
	PrepareAndSignOrder(req SubmitOrderReq) (SignedTx, error)
	PrepareAndSignCancel(req CancelOrderReq) (SignedTx, error)
	PrepareAndSignScheduleCancel(nonce, deadlineMs uint64) (SignedTx, error)
	BroadcastSigned(ctx context.Context, tx SignedTx) (SubmitOrderResp, error)
}

type AlertSink interface {
	NotifyAlert(ctx context.Context, ev AlertEvent) error
}

type VenuePorts struct {
	Exec           ExecutionPort
	Signed         SignedOrderPort
	ScheduleCancel ScheduleCancelPort
	Feed           FeedEventSource
}

type PortFactory func(realm spec.Realm, marketType spec.MarketType) (VenuePorts, error)
