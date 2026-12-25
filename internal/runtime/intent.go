package runtime

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type RunMode uint8

const (
	RunModeSimulatedBacktest RunMode = iota
	RunModeForensicReplay
	RunModeOnline
)

func (m RunMode) Valid() bool { return m <= RunModeOnline }

type IntentAction uint8

const (
	IntentSubmit IntentAction = iota
	IntentCancel
)

var ErrInvalidIntentAction = errors.New("runtime: invalid intent action")

func (a IntentAction) Valid() bool { return a == IntentSubmit || a == IntentCancel }
func (a IntentAction) String() string {
	if a == IntentSubmit {
		return "submit"
	}
	if a == IntentCancel {
		return "cancel"
	}
	return ""
}
func (a IntentAction) MarshalText() ([]byte, error) {
	s := a.String()
	if s == "" {
		return nil, fmt.Errorf("%w: %d", ErrInvalidIntentAction, a)
	}
	return []byte(s), nil
}
func (a *IntentAction) UnmarshalText(text []byte) error {
	switch string(text) {
	case "submit", "":
		*a = IntentSubmit
		return nil
	case "cancel":
		*a = IntentCancel
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidIntentAction, string(text))
	}
}

type CancelReason string

const (
	CancelReasonCorpAction       CancelReason = "corp_action"
	CancelReasonLiquidation      CancelReason = "liquidation"
	CancelReasonInsufficientCash CancelReason = "insufficient_cash"
	CancelReasonExpired          CancelReason = "expired"
	CancelReasonPostOnlyCross    CancelReason = "post_only_cross"
)

type Intent struct {
	IntentID            string            `json:"intent_id"`
	Action              IntentAction      `json:"action"`
	TargetClientOrderID string            `json:"target_client_order_id,omitempty"`
	Realm               spec.Realm        `json:"realm"`
	SleeveID            string            `json:"sleeve_id,omitempty"`
	InstrumentID        spec.InstrumentID `json:"instrument_id"`
	Side                spec.Side         `json:"side"`
	OrderType           spec.OrderType    `json:"order_type"`
	TIF                 spec.TimeInForce  `json:"tif"`
	Qty                 fixed.Int128      `json:"qty"`
	LimitPrice          fixed.Int128      `json:"limit_price,omitempty"`
	StopPrice           fixed.Int128      `json:"stop_price,omitempty"`
	ReduceOnly          bool              `json:"reduce_only,omitempty"`
	LocateID            string            `json:"locate_id,omitempty"`
	CancelSticky        bool              `json:"cancel_sticky,omitempty"`
}

type BoundIntent struct {
	ClientOrderID string `json:"client_order_id"`
	Intent        Intent `json:"intent"`
}

type RejectEvent struct {
	ReasonCode  string
	Correlation spec.CorrelationEnvelope
}

type StepOutput struct {
	Intents     []BoundIntent
	Journal     []ledger.JournalEntry
	Rejects     []RejectEvent
	RollingHash Hash32
	Halted      bool
}

type Strategy interface {
	OnFact(ev timeline.Causal[timeline.Fact], view PortfolioView) error
	OnDecision(availUs int64, view PortfolioView) ([]Intent, error)
	OnWarmupFact(ev timeline.Causal[timeline.Fact], view PortfolioView) error
	Ready() bool
	CanonicalSpec() string
	Snapshot() ([]byte, error)
	Restore(data []byte) error
}

type PortfolioView interface {
	spec.InstrumentInterner
	DefaultRealm() spec.Realm
	Realms() []spec.Realm
	RealmForInstrument(id spec.InstrumentID) (spec.Realm, bool)
	Cash(realm spec.Realm, asset spec.AssetID) fixed.Int128
	UnsettledCash(realm spec.Realm, asset spec.AssetID) fixed.Int128
	LockedCollateral(realm spec.Realm, asset spec.AssetID) fixed.Int128
	FreeMargin(realm spec.Realm, asset spec.AssetID) (fixed.Int128, error)
	Equity(realm spec.Realm, quoteAsset spec.AssetID) (fixed.Int128, error)
	HeldInstruments(realm spec.Realm) []spec.InstrumentID
	MarkPrice(id spec.InstrumentID) (price fixed.Int128, availUs int64, ok bool)
	Position(realm spec.Realm, id spec.InstrumentID) PositionSnapshot
	WorkingOrders(realm spec.Realm, id spec.InstrumentID) []WorkingOrderView
}

type PositionSnapshot struct {
	Realm        spec.Realm
	InstrumentID spec.InstrumentID
	NetQty       fixed.Int128
	AvgEntry     fixed.Int128
	Unrealized   fixed.Int128
}

type WorkingOrderView struct {
	ClientOrderID          string            `json:"client_order_id"`
	VenueOrderID           string            `json:"venue_order_id"`
	Realm                  spec.Realm        `json:"realm"`
	SleeveID               string            `json:"sleeve_id"`
	InstrumentID           spec.InstrumentID `json:"instrument_id"`
	Side                   spec.Side         `json:"side"`
	OrderType              spec.OrderType    `json:"order_type"`
	TIF                    spec.TimeInForce  `json:"tif"`
	State                  spec.OrderState   `json:"state"`
	Qty                    fixed.Int128      `json:"qty"`
	FilledQty              fixed.Int128      `json:"filled_qty"`
	ReconciledCumFilledQty fixed.Int128      `json:"reconciled_cum_filled_qty"`
	CumFillNotional        fixed.Int128      `json:"cum_fill_notional"`
	CumFee                 fixed.Int128      `json:"cum_fee"`
	CumTax                 fixed.Int128      `json:"cum_tax"`
	LimitPrice             fixed.Int128      `json:"limit_price"`
	StopPrice              fixed.Int128      `json:"stop_price"`
	ReduceOnly             bool              `json:"reduce_only"`
	LocateID               string            `json:"locate_id,omitempty"`
	CancelRequested        bool              `json:"cancel_requested"`
	CancelSticky           bool              `json:"cancel_sticky,omitempty"`
	NotFoundCount          int               `json:"not_found_count"`
	SubmittedAtUs          int64             `json:"submitted_at_us"`
	ExpiresAfterMs         uint64            `json:"expires_after_ms"`
	TerminalAtUs           int64             `json:"terminal_at_us"`
}

type RunConfig struct {
	Mode                     RunMode
	Registry                 *spec.Registry
	Interner                 spec.InstrumentInterner
	DefaultRealm             spec.Realm
	DefaultSleeveID          string
	InstrumentRealms         map[spec.InstrumentID]spec.Realm
	InitialCapital           map[spec.Realm]map[spec.AssetID]fixed.Int128
	ReportingCurrency        spec.AssetID
	BarInterval              string
	EvalReturnInterval       spec.ReturnInterval
	FillDelayBars            int
	CostStressMultiplier     int
	LiquidityPolicy          spec.LiquidityPolicy
	MaxParticipationBps      fixed.Bps
	AssetSpecProvider        spec.AssetSpecProvider
	PreTradeRules            []spec.PreTradeRiskRule
	PositionRiskRules        []spec.PositionRiskRule
	MarginRules              map[spec.VenueID]spec.MarginRule
	PrefixHashCutoffUs       int64
	StopAfterExtraTimestamps int
	TelemetrySink            TelemetrySink
}

type FactSource interface {
	Next() (timeline.Fact, bool)
	Err() error
	Close() error
}

type orderIDSeed struct {
	ns, sleeve string
	realm      spec.Realm
	a, b       uint64
	hasB       bool
}

func deriveOrderID(s orderIDSeed) string {
	h := sha256.New()
	h.Write([]byte(s.ns))
	h.Write([]byte{0})
	h.Write([]byte(s.realm.String()))
	h.Write([]byte{0})
	h.Write([]byte(s.sleeve))
	h.Write([]byte{0})
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[0:8], s.a)
	if s.hasB {
		binary.BigEndian.PutUint64(buf[8:16], s.b)
		h.Write(buf[:])
	} else {
		h.Write(buf[:8])
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func DeriveIntentClientOrderID(realm spec.Realm, sleeveID string, decisionSeq uint64, intentIdx int) string {
	return deriveOrderID(orderIDSeed{ns: "intent", realm: realm, sleeve: sleeveID, a: decisionSeq, b: uint64(intentIdx), hasB: true})
}

func DeriveExternalClientOrderID(realm spec.Realm, sleeveID string, seq uint64) string {
	return deriveOrderID(orderIDSeed{ns: "external", realm: realm, sleeve: sleeveID, a: seq})
}

var (
	sideCodes = [3]spec.Side{"", spec.SideBuy, spec.SideSell}
	otCodes   = [4]spec.OrderType{"", spec.OrderMarket, spec.OrderLimit, spec.OrderStopLimit}
	tifCodes  = [8]spec.TimeInForce{"", spec.TIFGTC, spec.TIFIOC, spec.TIFFOK, spec.TIFPostOnly, spec.TIFDay, spec.TIFMOO, spec.TIFMOC}
)

func decodeSide(v uint8) spec.Side           { return slicePick(sideCodes[:], v) }
func encodeSide(s spec.Side) uint8           { return sliceIndex(sideCodes[:], s) }
func decodeOrderType(v uint8) spec.OrderType { return slicePick(otCodes[:], v) }
func encodeOrderType(o spec.OrderType) uint8 { return sliceIndex(otCodes[:], o) }
func decodeTIF(v uint8) spec.TimeInForce     { return slicePick(tifCodes[:], v) }
func encodeTIF(t spec.TimeInForce) uint8     { return sliceIndex(tifCodes[:], t) }

func slicePick[T comparable](arr []T, idx uint8) T {
	var zero T
	if int(idx) < len(arr) {
		return arr[idx]
	}
	return zero
}
func sliceIndex[T comparable](arr []T, v T) uint8 {
	for i := 1; i < len(arr); i++ {
		if arr[i] == v {
			return uint8(i)
		}
	}
	return 0
}

type observedInterner struct {
	base     spec.InstrumentInterner
	observed map[uint32]bool
}

func newObservedInterner(base spec.InstrumentInterner) *observedInterner {
	return &observedInterner{base: base, observed: make(map[uint32]bool)}
}
func (o *observedInterner) observeKey(key uint32) {
	if key != 0 {
		o.observed[key] = true
	}
}
func (o *observedInterner) observeID(id spec.InstrumentID) {
	if o.base != nil && !id.IsZero() {
		if key, ok := o.base.KeyFor(id); ok {
			o.observed[key] = true
		}
	}
}
func (o *observedInterner) InstrumentByKey(key uint32) (spec.InstrumentID, bool) {
	if o.base == nil || !o.observed[key] {
		return spec.InstrumentID{}, false
	}
	return o.base.InstrumentByKey(key)
}
func (o *observedInterner) KeyFor(id spec.InstrumentID) (uint32, bool) {
	if o.base == nil {
		return 0, false
	}
	if key, ok := o.base.KeyFor(id); ok && o.observed[key] {
		return key, true
	}
	return 0, false
}
func (o *observedInterner) BoardFor(id spec.InstrumentID) (spec.Board, bool) {
	if _, ok := o.KeyFor(id); !ok {
		return "", false
	}
	return o.base.BoardFor(id)
}
func (o *observedInterner) Entries() []spec.InternedInstrument {
	if o.base == nil {
		return nil
	}
	out := make([]spec.InternedInstrument, 0, len(o.observed))
	for _, e := range o.base.Entries() {
		if o.observed[e.Key] {
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b spec.InternedInstrument) int {
		if a.Key < b.Key {
			return -1
		}
		if a.Key > b.Key {
			return 1
		}
		return 0
	})
	return out
}
