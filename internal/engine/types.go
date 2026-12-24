package engine

import (
	"errors"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var (
	ErrHoldoutSealed           = errors.New("engine: holdout window is physically sealed without prereg unlock token")
	ErrHoldoutTokenUsed        = errors.New("engine: holdout unlock token already consumed")
	ErrHoldoutTokenMismatch    = errors.New("engine: holdout unlock token mismatch")
	ErrInvalidDelay            = errors.New("engine: fill delay must be >= 1 bar")
	ErrInvalidParticipationCap = errors.New("engine: participation cap bps must be in [0, 10000]")
	ErrInvalidShortConfig      = errors.New("engine: invalid short configuration")
	ErrInvalidFactPayload      = errors.New("engine: invalid fact payload for kind")
	ErrContextClosed           = errors.New("engine: CausalContext accessed outside OnDecision")
)

const (
	MaxMissingBarSessions     = 5
	MaxGTCSessions            = 20
	maxHoldoutReportingLagDay = 180
)

type RunConfig struct {
	Mode                execution.Mode
	InitialCash         fixed.Cash
	Costs               instrument.CostSchedule
	IdleCashRateBps     fixed.Bps
	LiquidityPolicy     instrument.LiquidityPolicy
	FillDelayBars       int
	MaxParticipationBps fixed.Bps
	AllowShort          bool
	ShortCollateralBps  fixed.Bps
	DefaultBorrowFeeBps fixed.Bps
	ShortMaturityDays   int
	HoldoutStart        timeline.Date
	StopAfterDecision   timeline.DecisionTime
	Accounting          ledger.LotAccounting
	allowHoldout        bool
	holdoutSession      *HoldoutSession
}

func (c *RunConfig) AuthorizeHoldout(sess *HoldoutSession) {
	if c == nil {
		return
	}
	c.allowHoldout = true
	c.holdoutSession = sess
}

func (c *RunConfig) SealHoldout() {
	if c == nil {
		return
	}
	c.allowHoldout = false
	c.holdoutSession = nil
}

func (c RunConfig) HoldoutAuthorized() bool {
	return c.allowHoldout && c.holdoutSession != nil && c.holdoutSession.minted && !c.holdoutSession.closed.Load() && !c.holdoutSession.consumed.Load()
}

type EquityPoint struct {
	Date         timeline.Date
	DecisionTime timeline.DecisionTime
	Equity       fixed.Cash
	Cash         fixed.Cash
	PendingCash  fixed.Cash
}

type RejectedOrder struct {
	DecisionTime  timeline.DecisionTime
	Date          timeline.Date
	ClientOrderID string
	Symbol        string
	Side          ledger.Side
	Reason        string
}

type TradePnL struct {
	EntryDate timeline.Date
	ExitDate  timeline.Date
	Symbol    string
	NetPnL    fixed.Cash
	EntryCost fixed.Notional
	Closed    bool
}

type DecisionRecord struct {
	DecisionTime timeline.DecisionTime
	Orders       []execution.OrderRequest
}

type RunResult struct {
	Mode                  execution.Mode
	FinalLedger           *ledger.Ledger
	EquityCurve           []EquityPoint
	Fills                 []ledger.FillEvent
	FillDecisionTimes     []timeline.DecisionTime
	AllFillsVerifiedRaw   bool
	RejectedOrders        []RejectedOrder
	Decisions             []DecisionRecord
	TradePnLs             []TradePnL
	ConservationErr       error
	Marks                 map[string]fixed.Price
	VerifiedMarks         map[string]bool
	MarkDates             map[string]timeline.Date
	ZeroBasisEntitlements map[string]bool
}

type Strategy interface {
	Name() string
	OnDecision(ctx *CausalContext) ([]execution.OrderRequest, error)
}

func invokeOnDecision(strat Strategy, ctx *CausalContext) ([]execution.OrderRequest, error) {
	defer ctx.close()
	return strat.OnDecision(ctx)
}

type pendingOrder struct {
	req                execution.OrderRequest
	submittedAt        timeline.DecisionTime
	submittedDate      timeline.Date
	barsRemaining      int
	missingBarSessions int
	lastCheckedBarDate timeline.Date
	lastGTCSessionDate timeline.Date
	gtcBarsSeen        int
	stopTriggered      bool
	matchingSince      timeline.Date
}

type entitlementMarkSpec struct {
	underlying string
	subPrice   fixed.Price
}

type symbolEpisode struct {
	symbol         string
	entryDate      timeline.Date
	exitDate       timeline.Date
	entryCostTicks int64
	netPnLTicks    int64
}
