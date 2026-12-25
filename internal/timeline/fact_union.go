package timeline

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
)

type FactKind uint8

const (
	FactUniverseStatus FactKind = iota + 1
	FactCorpAction
	FactFXRate
	FactMarkIndex
	FactFundingRate
	FactBar
	FactQuoteL1
	FactTradeTick
	FactBookL2Snapshot
	FactBookL2Delta
	FactSeries
	FactDisclosure
	FactHorizonWatermark
	FactOrderDispatched
	FactOrderBroadcastAccepted
	FactCancelBroadcastAccepted
	FactOrderAck
	FactOrderReject
	FactOrderFill
	FactOrderCancel
	FactOrderCancelReject
	FactOrderUnknown
	FactLiquidationOrADL
	FactExternalOrderSubmitted
	FactRiskControlEvent
)

const (
	FactFlagWarmup uint16 = 1 << iota
	FactFlagDecisionBarrier
	FactFlagFundingSettledOverride
	FactFlagCorpActionSettled
	FactFlagBarVerifiedRaw
	FactFlagBarHalted
	FactFlagBarDelisted
	FactFlagBarVITriggered
	FactFlagBarSessionNXTPre
	FactFlagBarSessionNXTAfter
)

const (
	UniverseListed   uint8 = 0
	UniverseHalted   uint8 = 1
	UniverseDelisted uint8 = 2
)

type MetricUnit uint8

const (
	UnitKRW    MetricUnit = 1
	UnitUSD    MetricUnit = 2
	UnitSHARES MetricUnit = 3
	UnitBPS    MetricUnit = 4
	UnitRATIO  MetricUnit = 5
	UnitINDEX  MetricUnit = 6
	UnitCOUNT  MetricUnit = 7
)

type BarPayload struct {
	Symbol    string
	Date      Date
	Open      fixed.Int128
	High      fixed.Int128
	Low       fixed.Int128
	Close     fixed.Int128
	PrevClose fixed.Int128
	Volume    fixed.Int128
	Flags     uint16
}

type TradeTickPayload struct {
	Price         fixed.Int128
	Qty           fixed.Int128
	AggressorSide uint8
	Sequence      uint64
}

type QuoteL1Payload struct {
	BidPrice fixed.Int128
	BidQty   fixed.Int128
	AskPrice fixed.Int128
	AskQty   fixed.Int128
}

type MarkIndexPayload struct {
	Mark               fixed.Int128
	Index              fixed.Int128
	UnderlyingRefClose fixed.Int128
}

type BookLevel struct {
	Price fixed.Int128
	Qty   fixed.Int128
}

type BookL2Payload struct {
	Bids []BookLevel
	Asks []BookLevel
}

type SeriesPayload struct {
	Date        Date
	Series      string
	Symbol      string
	Unit        MetricUnit
	Value       fixed.Int128
	RevisionID  string
	AvailableTs int64
}

func ValidateSeriesPayload(p SeriesPayload) error {
	if p.Date.IsZero() {
		return fmt.Errorf("%w: date required", ErrInvalidSeriesPayload)
	}
	if p.Series == "" || strings.TrimSpace(p.Series) != p.Series {
		return fmt.Errorf("%w: invalid series %q", ErrInvalidSeriesPayload, p.Series)
	}
	if strings.TrimSpace(p.Symbol) != p.Symbol {
		return fmt.Errorf("%w: invalid symbol %q", ErrInvalidSeriesPayload, p.Symbol)
	}
	if strings.TrimSpace(p.RevisionID) != p.RevisionID {
		return fmt.Errorf("%w: invalid revision_id %q", ErrInvalidSeriesPayload, p.RevisionID)
	}
	if !p.Unit.Valid() {
		return fmt.Errorf("%w: invalid metric unit %d", ErrInvalidSeriesPayload, p.Unit)
	}
	if p.AvailableTs <= 0 {
		return fmt.Errorf("%w: non-positive available_ts", ErrInvalidSeriesPayload)
	}
	return nil
}

type DisclosureMeta struct {
	RceptNo    string
	Supersedes string
	SubKind    uint16
}

type EquityPoint struct {
	AvailUs     int64
	Equity      fixed.Int128
	RFBenchmark fixed.Int128
}

type CorpActionAllocationOverride struct {
	ParentNewShares      *fixed.Int128 `json:"parent_new_shares,omitempty"`
	NewShares            fixed.Int128  `json:"new_shares"`
	CILCash              fixed.Int128  `json:"cil_cash"`
	CILCostBasis         fixed.Int128  `json:"cil_cost_basis"`
	WithholdingTax       fixed.Int128  `json:"withholding_tax"`
	GrossCashOverride    fixed.Int128  `json:"gross_cash_override"`
	ParentCostBasisDelta fixed.Int128  `json:"parent_cost_basis_delta"`
	CostBasisDelta       fixed.Int128  `json:"cost_basis_delta"`
}

type CorpActionPayload struct {
	Kind                    CorpActionKind                `json:"kind"`
	EntitlementInstrumentID string                        `json:"entitlement_instrument_id"`
	CashPerShare            fixed.Int128                  `json:"cash_per_share"`
	Num                     int64                         `json:"num"`
	Den                     int64                         `json:"den"`
	TaxBps                  fixed.Bps                     `json:"tax_bps"`
	Override                *CorpActionAllocationOverride `json:"override,omitempty"`
}

type ControlSource = uint8

const (
	ControlSourceReconcile ControlSource = iota + 1
	ControlSourceOperator
	ControlSourceWarmup
	ControlSourceSleeveGuard
	ControlSourceKillSwitch
	ControlSourceCoordinator
	ControlSourceBackpressure
	ControlSourceEmergencyFlatten
)

type OrderAction = uint8

const (
	OrderActionSubmit OrderAction = 1
	OrderActionCancel OrderAction = 2
)

type CancelStage = uint8

const (
	CancelStageLatched    CancelStage = 1
	CancelStageDispatched CancelStage = 2
)

type ControlMeta struct {
	ControlSource             ControlSource
	OrderAction               OrderAction
	CancelStage               CancelStage
	CancelSticky              bool
	HaltReasonMask            uint16
	HasPostFillIsolatedLocked bool
	PostFillIsolatedLocked    fixed.Int128
	WindowElapsed             bool
	ReasonCode                string
	RealmKey                  string
	SleeveID                  string
	IntentID                  string
	ClientOrderID             string
	VenueOrderID              string
	VenueFillID               string
	VenueEventID              string
	FeeAsset                  string
	LocateID                  string
	DecisionTimeUs            int64
	SubmittedAtUs             int64
	Nonce                     uint64
	ExpiresAfterMs            uint64
	Side                      uint8
	OrderType                 uint8
	TIF                       uint8
	ReduceOnly                bool
	Qty                       fixed.Int128
	CumFilledQty              fixed.Int128
	Price                     fixed.Int128
	LimitPrice                fixed.Int128
	StopPrice                 fixed.Int128
	Fee                       fixed.Int128
	Tax                       fixed.Int128
	InsuranceCredit           fixed.Int128
	RawJSON                   []byte
}

type sparseFact struct {
	series         SeriesPayload
	bids           []BookLevel
	asks           []BookLevel
	bookSeq        uint64
	disclosureMeta DisclosureMeta
	disclosureJSON []byte
	corpAction     CorpActionPayload
	hasControl     bool
	control        ControlMeta
}

type Fact struct {
	TS            Timestamps
	InstrumentKey uint32
	Flags         uint16
	Kind          FactKind
	Slots         [6]fixed.Int128
	aux           *sparseFact
}

func FactKindPriority(k FactKind) int {
	if !k.Valid() {
		return 255
	}
	return int(k - FactUniverseStatus)
}

func FactDiscriminator(f Fact) string {
	switch f.Kind {
	case FactSeries:
		if f.aux == nil {
			return ""
		}
		return strconv.Itoa(len(f.aux.series.Series)) + ":" + f.aux.series.Series + "|" + f.aux.series.RevisionID
	case FactDisclosure:
		if f.aux == nil {
			return ""
		}
		return f.aux.disclosureMeta.RceptNo
	case FactCorpAction:
		if f.aux == nil {
			return ""
		}
		return strconv.FormatUint(uint64(f.aux.corpAction.Kind), 10)
	case FactBookL2Snapshot, FactBookL2Delta:
		if f.aux == nil {
			return ""
		}
		return strconv.FormatUint(f.aux.bookSeq, 10)
	case FactTradeTick:
		return strconv.FormatUint(slotToUint64(f.Slots[3]), 10)
	default:
		return ""
	}
}
