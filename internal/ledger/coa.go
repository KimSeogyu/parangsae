package ledger

import (
	"errors"
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

var (
	ErrInsufficientCash         = errors.New("ledger: insufficient settled cash")
	ErrInsufficientMargin       = errors.New("ledger: insufficient margin")
	ErrLocateRequired           = errors.New("ledger: locate_id required for online short entry")
	ErrSpotZeroCrossUnsupported = errors.New("ledger: spot single-fill zero-cross flip unsupported")
	ErrInvalidShortMaturity     = errors.New("ledger: short maturity days out of [1, 365]")
	ErrShortCorpActionConflict  = errors.New("ledger: corporate action conflicts with open short position")
	ErrConservationViolation    = errors.New("ledger: double-entry conservation or rounding dust violation")
	ErrStaleMark                = errors.New("ledger: stale or missing mark price")
	ErrStaleFX                  = errors.New("ledger: stale or missing fx rate")
	ErrSharesLocked             = errors.New("ledger: shares locked by appraisal")
)

type Bucket string

const (
	BucketSettledCash            Bucket = "SettledCash"
	BucketUnsettledCash          Bucket = "UnsettledCash"
	BucketLockedCollateral       Bucket = "LockedCollateral"
	BucketPositionInventory      Bucket = "PositionInventory"
	BucketPositionCost           Bucket = "PositionCost"
	BucketPerpLongNotional       Bucket = "PerpLongNotional"
	BucketFeeExpense             Bucket = "FeeExpense"
	BucketTaxExpense             Bucket = "TaxExpense"
	BucketBorrowExpense          Bucket = "BorrowExpense"
	BucketLiquidationAdjustment  Bucket = "LiquidationAdjustment"
	BucketPaidInCapital          Bucket = "PaidInCapital"
	BucketShortLiability         Bucket = "ShortLiability"
	BucketShortInventory         Bucket = "ShortInventory"
	BucketBorrowPayable          Bucket = "BorrowPayable"
	BucketPerpShortNotional      Bucket = "PerpShortNotional"
	BucketRealizedPnL            Bucket = "RealizedPnL"
	BucketFundingPnL             Bucket = "FundingPnL"
	BucketDividendIncome         Bucket = "DividendIncome"
	BucketInterestIncome         Bucket = "InterestIncome"
	BucketTradingClearing        Bucket = "TradingClearing"
	BucketPerpNotionalClearing   Bucket = "PerpNotionalClearing"
	BucketSleeveTransferClearing Bucket = "SleeveTransferClearing"
	BucketFXTranslation          Bucket = "FXTranslation"
	BucketRoundingDust           Bucket = "RoundingDust"
)

func (b Bucket) Valid() bool {
	return b.IsDebitNormal() || b.isCreditNormal()
}

func (b Bucket) isCreditNormal() bool {
	switch b {
	case BucketPaidInCapital, BucketShortLiability, BucketShortInventory, BucketBorrowPayable, BucketPerpShortNotional,
		BucketRealizedPnL, BucketFundingPnL, BucketDividendIncome, BucketInterestIncome,
		BucketTradingClearing, BucketPerpNotionalClearing, BucketSleeveTransferClearing, BucketFXTranslation, BucketRoundingDust:
		return true
	default:
		return false
	}
}

func (b Bucket) IsDebitNormal() bool {
	switch b {
	case BucketSettledCash, BucketUnsettledCash, BucketLockedCollateral, BucketPositionInventory, BucketPositionCost,
		BucketPerpLongNotional, BucketFeeExpense, BucketTaxExpense, BucketBorrowExpense, BucketLiquidationAdjustment:
		return true
	default:
		return false
	}
}

type SettlementSource string

const (
	SettlementLongSale  SettlementSource = "long_sale"
	SettlementShortSale SettlementSource = "short_sale"
)

type CoAKey struct {
	Realm        spec.Realm
	SleeveID     string
	AssetID      spec.AssetID
	InstrumentID spec.InstrumentID
	Bucket       Bucket
}

func (k CoAKey) Validate() error {
	if err := k.Realm.Validate(); err != nil {
		return err
	}
	if strings.ContainsRune(k.SleeveID, '|') {
		return fmt.Errorf("ledger: invalid sleeve_id %q", k.SleeveID)
	}
	if k.AssetID == "" || strings.ContainsRune(string(k.AssetID), '|') {
		return fmt.Errorf("ledger: invalid asset_id %q", k.AssetID)
	}
	if err := k.InstrumentID.Validate(); !k.InstrumentID.IsZero() && err != nil {
		return err
	}
	if !k.Bucket.Valid() {
		return fmt.Errorf("ledger: invalid bucket %q", k.Bucket)
	}
	return nil
}

func (k CoAKey) MarshalText() ([]byte, error) {
	if err := k.Validate(); err != nil {
		return nil, err
	}
	instStr := ""
	if !k.InstrumentID.IsZero() {
		instStr = k.InstrumentID.String()
	}
	return []byte(k.Realm.String() + "|" + k.SleeveID + "|" + string(k.AssetID) + "|" + instStr + "|" + string(k.Bucket)), nil
}

func (k *CoAKey) UnmarshalText(text []byte) error {
	parts := strings.Split(string(text), "|")
	if len(parts) != 5 {
		return fmt.Errorf("ledger: invalid CoAKey %q", string(text))
	}
	realm, err := spec.ParseRealm(parts[0])
	if err != nil {
		return err
	}
	var inst spec.InstrumentID
	if parts[3] != "" {
		if inst, err = spec.ParseInstrumentID(parts[3]); err != nil {
			return err
		}
	}
	parsed := CoAKey{Realm: realm, SleeveID: parts[1], AssetID: spec.AssetID(parts[2]), InstrumentID: inst, Bucket: Bucket(parts[4])}
	if err := parsed.Validate(); err != nil {
		return err
	}
	*k = parsed
	return nil
}

type PostingLine struct {
	Key    CoAKey
	Debit  fixed.Int128
	Credit fixed.Int128
}

type JournalEntry struct {
	Seq         uint64
	AvailUs     int64
	Kind        string
	EpisodeID   uint64
	Correlation spec.CorrelationEnvelope
	Lines       []PostingLine
}

type CostLot struct {
	SleeveID        string            `json:"sleeve_id"`
	InstrumentID    spec.InstrumentID `json:"instrument_id"`
	IsShort         bool              `json:"is_short"`
	Qty             fixed.Int128      `json:"qty"`
	CostBasis       fixed.Int128      `json:"cost_basis"`
	UnitCost        fixed.Int128      `json:"unit_cost"`
	OpenedAvailUs   int64             `json:"opened_avail_us"`
	MaturityAvailUs int64             `json:"maturity_avail_us"`
	LocateID        string            `json:"locate_id,omitempty"`
}

type PendingSettlement struct {
	ID              uint64            `json:"id"`
	EpisodeID       uint64            `json:"episode_id"`
	SleeveID        string            `json:"sleeve_id"`
	SourceKind      SettlementSource  `json:"source_kind"`
	Asset           spec.AssetID      `json:"asset"`
	InstrumentID    spec.InstrumentID `json:"instrument_id"`
	MaturityAvailUs int64             `json:"maturity_avail_us"`
	RemainingAmount fixed.Int128      `json:"remaining_amount"`
}

type BootstrapPosition struct {
	SleeveID       string            `json:"sleeve_id"`
	InstrumentID   spec.InstrumentID `json:"instrument_id"`
	SignedQty      fixed.Int128      `json:"signed_qty"`
	AvgEntry       fixed.Int128      `json:"avg_entry"`
	IsolatedLocked fixed.Int128      `json:"isolated_locked,omitempty"`
	InitialMargin  fixed.Int128      `json:"initial_margin,omitempty"`
	MarginMode     spec.MarginMode   `json:"margin_mode"`
}

type BootstrapRequest struct {
	AvailUs           int64                                    `json:"avail_us"`
	DefaultSleeveID   string                                   `json:"default_sleeve_id,omitempty"`
	SettledBalances   map[spec.AssetID]fixed.Int128            `json:"settled_balances"`
	UnsettledBalances map[spec.AssetID]fixed.Int128            `json:"unsettled_balances,omitempty"`
	SleeveAllocations map[string]map[spec.AssetID]fixed.Int128 `json:"sleeve_allocations,omitempty"`
	Positions         []BootstrapPosition                      `json:"positions,omitempty"`
	Correlation       spec.CorrelationEnvelope                 `json:"correlation"`
}

type EntitlementSpec struct {
	UnderlyingInstrumentID spec.InstrumentID `json:"underlying_instrument_id"`
	SubscriptionPrice      fixed.Int128      `json:"subscription_price"`
	GrantAvailUs           int64             `json:"grant_avail_us"`
}

type GLSnapshot struct {
	Balances              map[CoAKey]fixed.Int128                          `json:"balances"`
	OpenLots              []CostLot                                        `json:"open_lots"`
	ShortLots             []CostLot                                        `json:"short_lots"`
	PendingSettlements    []PendingSettlement                              `json:"pending_settlements"`
	LockedQty             map[CoAKey]fixed.Int128                          `json:"locked_qty"`
	EntitlementSpecs      map[string]map[spec.InstrumentID]EntitlementSpec `json:"entitlement_specs"`
	LastInterestAccrualUs map[spec.AssetID]int64                           `json:"last_interest_accrual_us"`
	LastBorrowAccrualUs   map[spec.InstrumentID]int64                      `json:"last_borrow_accrual_us"`
	NextSeq               uint64                                           `json:"next_seq"`
}

type MarkQuote struct {
	Price              fixed.Int128 `json:"price"`
	BidPrice           fixed.Int128 `json:"bid_price,omitzero"`
	AskPrice           fixed.Int128 `json:"ask_price,omitzero"`
	IndexPrice         fixed.Int128 `json:"index_price,omitzero"`
	UnderlyingRefClose fixed.Int128 `json:"underlying_ref_close,omitzero"`
	TsUtcUs            int64        `json:"ts_utc_us"`
	BidTsUtcUs         int64        `json:"bid_ts_utc_us,omitempty"`
	AskTsUtcUs         int64        `json:"ask_ts_utc_us,omitempty"`
	HasBid             bool         `json:"has_bid,omitempty"`
	HasAsk             bool         `json:"has_ask,omitempty"`
}

type MarkLookup func(spec.InstrumentID) (MarkQuote, bool)
type FXLookup func(from, to spec.AssetID) (fixed.Int128, int64, bool)

type MarginQuery struct {
	NowUs                    int64
	Asset                    spec.AssetID
	ReservedCash, ReservedIM fixed.Int128
	Marks                    MarkLookup
	FX                       FXLookup
}

type FillPosting struct {
	AvailUs                int64
	SleeveID               string
	InstrumentID           spec.InstrumentID
	Side                   spec.Side
	Qty, Price, MarkPrice  fixed.Int128
	Fee, Tax               fixed.Int128
	FeeAsset               spec.AssetID
	EpisodeID              uint64
	LocateID               string
	PostFillIsolatedLocked *fixed.Int128
	Correlation            spec.CorrelationEnvelope
}

type SettlementRequest struct {
	AvailUs         int64
	SleeveID        string
	Asset           spec.AssetID
	SettledOverride *fixed.Int128
	Correlation     spec.CorrelationEnvelope
}

type FXPosting struct {
	AvailUs               int64
	SleeveID              string
	FromAsset, ToAsset    spec.AssetID
	FromAmount, Rate, Fee fixed.Int128
	FeeAsset              spec.AssetID
	Correlation           spec.CorrelationEnvelope
}

type CashFlowPosting struct {
	AvailUs     int64
	SleeveID    string
	Asset       spec.AssetID
	Delta       fixed.Int128
	ReasonCode  string
	Correlation spec.CorrelationEnvelope
}

type LiquidationPosting struct {
	AvailUs                                              int64
	SleeveID                                             string
	InstrumentID                                         spec.InstrumentID
	CloseQty, ExecPrice, MarkPrice, Fee, InsuranceCredit fixed.Int128
	FeeAsset                                             spec.AssetID
	PostFillIsolatedLocked                               *fixed.Int128
	Correlation                                          spec.CorrelationEnvelope
}

type IsolatedCollateralPosting struct {
	AvailUs      int64
	SleeveID     string
	InstrumentID spec.InstrumentID
	Delta        fixed.Int128
	Correlation  spec.CorrelationEnvelope
}

type perpCloseReq struct {
	sleeve              string
	id                  spec.InstrumentID
	inst                spec.InstrumentSpec
	listing             spec.ListingSpec
	closeQty, execPrice fixed.Int128
}

type perpCloseCtx struct {
	req                                         perpCloseReq
	wasLong, isFull                             bool
	openAbs, curNotional, releasedNotional, pnl fixed.Int128
}
