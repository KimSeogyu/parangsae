package execution

import (
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/forward"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/runtime"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

type MoneyLimit struct {
	Asset  spec.AssetID `json:"asset"`
	Amount fixed.Int128 `json:"amount"`
}

type StrategyRuntimeMeta struct {
	Factory          func() runtime.Strategy
	AssetClass       spec.AssetClass
	SelectsByFilings bool
	Expected         forward.ExpectedCodeVersions
}

type PendingDispatchItem struct {
	BoundIntent       runtime.BoundIntent `json:"bound_intent"`
	DispatchHaltEpoch uint64              `json:"dispatch_halt_epoch"`
	BarrierAvailUs    int64               `json:"barrier_avail_us"`
}

type SleeveQueueWALPayload struct {
	Op            string               `json:"op"`
	Item          *PendingDispatchItem `json:"item,omitempty"`
	ClientOrderID string               `json:"client_order_id,omitempty"`
	Reason        string               `json:"reason,omitempty"`
}

type SingleRealmConfig struct {
	Realm               spec.Realm
	RealmRoot           string
	SpecDir             string
	Registry            *spec.Registry
	StrategyID          string
	AssetClass          spec.AssetClass
	SelectsByFilings    bool
	StrategyFactory     func() runtime.Strategy
	AssetSpecProvider   spec.AssetSpecProvider
	PositionRiskRules   []spec.PositionRiskRule
	ClockOffsetUs       int64
	ExpectedVersions    forward.ExpectedCodeVersions
	ReceiptPath         string
	TrialLogPath        string
	ReportingCurrency   spec.AssetID
	BarInterval         string
	Universe            []spec.InstrumentID
	Boards              map[spec.InstrumentID]spec.Board
	DetailTy            []string
	CacheDir            string
	MaxOrderNotional    *MoneyLimit
	MaxDailyLoss        *MoneyLimit
	MaxSlippageBps      fixed.Bps
	CashTolerance       map[spec.AssetID]fixed.Int128
	PollInterval        time.Duration
	PollTimeout         time.Duration
	Once                bool
	BootstrapFromBroker bool
	ResetHalt           bool
	PortFactory         PortFactory
	AlertSink           AlertSink
}

type MultiSleeveLiveConfig struct {
	Realm               spec.Realm
	RealmRoot           string
	SpecDir             string
	Registry            *spec.Registry
	SleevesConfigPath   string
	CacheDir            string
	StrategyMeta        map[string]StrategyRuntimeMeta
	PositionRiskRules   []spec.PositionRiskRule
	ClockOffsetUs       int64
	CashTolerance       map[spec.AssetID]fixed.Int128
	PollInterval        time.Duration
	PollTimeout         time.Duration
	Once                bool
	BootstrapFromBroker bool
	ResetHalt           bool
	PortFactory         PortFactory
	AlertSink           AlertSink
}

type EmergencyFlattenRequest struct {
	RealmRoot         string
	Realm             spec.Realm
	MarketType        spec.MarketType
	HedgeGroupPath    string
	SpecDir           string
	Registry          *spec.Registry
	AssetSpecProvider spec.AssetSpecProvider
	ReduceOnly        bool
	MaxSlippageBps    fixed.Bps
	ForceVenueState   bool
	Timeout           time.Duration
	PortFactory       PortFactory
	AlertSink         AlertSink
}

type EmergencyFlattenResult struct {
	FlattenedOrders    int
	RemainingPositions map[spec.Realm]int
	OfflinePath        bool
}

type MultiSleeveReplayConfig struct {
	BaseSnapshotPath  string
	Registry          *spec.Registry
	SleevesConfigPath string
	StrategyFactories map[string]func() runtime.Strategy
}

type MultiSleeveReplayResult struct {
	PhysicalGL   ledger.GLSnapshot
	SleeveStates map[string]runtime.StateSnapshot
	FinalWALSeq  uint64
	RollingHash  runtime.Hash32
}

type HedgeGroupLiveConfig struct {
	Env                 spec.Env
	RealmRoot           string
	SpecDir             string
	Registry            *spec.Registry
	HedgeGroupPath      string
	StrategyID          string
	AssetClass          spec.AssetClass
	SelectsByFilings    bool
	StrategyFactory     func() runtime.Strategy
	AssetSpecProvider   spec.AssetSpecProvider
	PositionRiskRules   []spec.PositionRiskRule
	ClockOffsetUs       int64
	ExpectedVersions    forward.ExpectedCodeVersions
	ReceiptPath         string
	TrialLogPath        string
	CashTolerance       map[spec.AssetID]fixed.Int128
	PollInterval        time.Duration
	PollTimeout         time.Duration
	Once                bool
	BootstrapFromBroker bool
	ResetHalt           bool
	PortFactory         PortFactory
	AlertSink           AlertSink
}

type DissolveConfig struct {
	Env            spec.Env
	RealmRoot      string
	SpecDir        string
	Registry       *spec.Registry
	HedgeGroupPath string
	PortFactory    PortFactory
}

type UnderlyingImbalanceState struct {
	State              string       `json:"state"`
	GraceDeadlineUtcUs int64        `json:"grace_deadline_utc_us"`
	RelaxStep          int          `json:"relax_step"`
	NetDelta           fixed.Int128 `json:"net_delta"`
	Reason             string       `json:"reason"`
}

type CoordinatorSnapshot struct {
	HedgeGroupID               string                              `json:"hedge_group_id"`
	EntryHalted                bool                                `json:"entry_halted"`
	EntryHaltReason            string                              `json:"entry_halt_reason"`
	State                      string                              `json:"state"`
	FailingRealm               string                              `json:"failing_realm"`
	GraceDeadlineUtcUs         int64                               `json:"grace_deadline_utc_us"`
	DeleverageRelaxStep        int                                 `json:"deleverage_relax_step"`
	GroupDailyBaseline         runtime.DailyPnLBaseline            `json:"group_daily_baseline"`
	ImbalancesByUnderlying     map[string]UnderlyingImbalanceState `json:"imbalances_by_underlying"`
	ConfirmedDeltaByUnderlying map[string]fixed.Int128             `json:"confirmed_delta_by_underlying"`
	KnownBaseFeeDust           map[string]fixed.Int128             `json:"known_base_fee_dust"`
	Reason                     string                              `json:"reason"`
}

type MultiRealmReplayConfig struct {
	BaseSnapshotPath  string
	Registry          *spec.Registry
	HedgeGroupPath    string
	StrategyFactory   func() runtime.Strategy
	AssetSpecProvider spec.AssetSpecProvider
}

type MultiRealmReplayResult struct {
	State            runtime.StateSnapshot
	CoordinatorState CoordinatorSnapshot
	FinalWALSeq      uint64
	RollingHash      runtime.Hash32
}
