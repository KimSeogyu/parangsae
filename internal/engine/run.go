package engine

import (
	"errors"
	"sort"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

type barCapKey struct {
	sym string
	idx int
}

type runState struct {
	cfg               RunConfig
	strat             Strategy
	stream            *timeline.Stream
	cur               timeline.StreamCursor
	led               *ledger.Ledger
	conservation      *ledger.ConservationCheck
	res               *RunResult
	effCollateralBps  fixed.Bps
	effMaturityDays   int
	missingBarLimit   int
	latestBars        map[string]pit.MarketBar
	directBarMark     map[string]bool
	delistedSyms      map[string]bool
	seenOrderIDs      map[string]bool
	entitlementSpecs  map[string]entitlementMarkSpec
	discIdx           *pit.DisclosureIndex
	fundIdx           *pit.FundamentalIndex
	seriesIdx         *pit.SeriesIndex
	parentSym         map[string]string
	childrenByRoot    map[string][]string
	activeEpisodes    map[string]*symbolEpisode
	queued            []pendingOrder
	stepFactsBuf      []timeline.Causal[timeline.Fact]
	stepBars          []pit.MarketBar
	stepActions       []ledger.CorpAction
	barsBySym         map[string][]pit.MarketBar
	offeredBars       offeredBars
	pendingBySym      map[string]int
	barFilledQtyTicks map[barCapKey]int64
	preCloseMarks     map[string]fixed.Price
	openMarks         map[string]fixed.Price
	preCloseMarksBuf  map[string]fixed.Price
	openMarksBuf      map[string]fixed.Price
	prevAcctDate      timeline.Date
	lastCtxDate       timeline.Date
}

func validateRunConfig(cfg RunConfig) error {
	if err := cfg.Costs.Validate(); err != nil {
		return err
	}
	if cfg.FillDelayBars < 1 {
		return ErrInvalidDelay
	}
	if cfg.MaxParticipationBps.Int64() < 0 || cfg.MaxParticipationBps.Int64() > fixed.BpsDenom {
		return ErrInvalidParticipationCap
	}
	if cfg.ShortMaturityDays < 0 || cfg.ShortMaturityDays > 365 || cfg.ShortCollateralBps.Int64() < 0 || cfg.DefaultBorrowFeeBps.Int64() < 0 {
		return ErrInvalidShortConfig
	}
	return nil
}

func selectRunStream(stream *timeline.Stream, cfg RunConfig) (*timeline.Stream, error) {
	if cfg.allowHoldout {
		if cfg.HoldoutStart.IsZero() {
			return nil, ErrHoldoutSealed
		}
		sess := cfg.holdoutSession
		if sess == nil || !sess.minted || sess.preregSHA256 == "" || sess.hypothesisID == "" {
			return nil, ErrHoldoutSealed
		}
		if sess.closed.Load() || !sess.consumed.CompareAndSwap(false, true) {
			return nil, ErrHoldoutTokenUsed
		}
		return FilterHoldoutStream(stream, cfg.HoldoutStart), nil
	}
	if !cfg.HoldoutStart.IsZero() {
		return FilterDevStream(stream, cfg.HoldoutStart), nil
	}
	return stream, nil
}

func newRunState(stream *timeline.Stream, strat Strategy, cfg RunConfig, numTimes int) *runState {
	effCollateralBps := cfg.ShortCollateralBps
	if cfg.AllowShort && effCollateralBps.Int64() == 0 {
		effCollateralBps = fixed.NewBps(10500)
	}
	effMaturityDays := cfg.ShortMaturityDays
	if cfg.AllowShort && effMaturityDays == 0 {
		effMaturityDays = 90
	}
	led := ledger.New(cfg.InitialCash, cfg.Accounting)
	res := &RunResult{
		Mode:                  cfg.Mode,
		FinalLedger:           led,
		EquityCurve:           make([]EquityPoint, 0, numTimes),
		AllFillsVerifiedRaw:   true,
		Marks:                 make(map[string]fixed.Price),
		VerifiedMarks:         make(map[string]bool),
		ZeroBasisEntitlements: make(map[string]bool),
	}
	return &runState{
		cfg:               cfg,
		strat:             strat,
		stream:            stream,
		cur:               stream.Cursor(),
		led:               led,
		conservation:      ledger.NewConservationCheck(),
		res:               res,
		effCollateralBps:  effCollateralBps,
		effMaturityDays:   effMaturityDays,
		missingBarLimit:   max(MaxMissingBarSessions, cfg.FillDelayBars+4),
		latestBars:        make(map[string]pit.MarketBar),
		directBarMark:     make(map[string]bool),
		delistedSyms:      make(map[string]bool),
		seenOrderIDs:      make(map[string]bool),
		entitlementSpecs:  make(map[string]entitlementMarkSpec),
		discIdx:           pit.NewDisclosureIndex(),
		fundIdx:           pit.NewFundamentalIndex(),
		seriesIdx:         pit.NewSeriesIndex(),
		parentSym:         make(map[string]string),
		childrenByRoot:    make(map[string][]string),
		activeEpisodes:    make(map[string]*symbolEpisode),
		barsBySym:         make(map[string][]pit.MarketBar),
		offeredBars:       make(offeredBars),
		pendingBySym:      make(map[string]int),
		barFilledQtyTicks: make(map[barCapKey]int64),
		preCloseMarksBuf:  make(map[string]fixed.Price),
		openMarksBuf:      make(map[string]fixed.Price),
	}
}

func decisionTimesUpTo(times []timeline.DecisionTime, stop timeline.DecisionTime) []timeline.DecisionTime {
	if stop.Micros() <= 0 {
		return times
	}
	return times[:sort.Search(len(times), func(i int) bool { return times[i].Micros() > stop.Micros() })]
}

func Run(stream *timeline.Stream, strat Strategy, cfg RunConfig) (*RunResult, error) {
	if err := validateRunConfig(cfg); err != nil {
		return nil, err
	}
	effectiveStream, err := selectRunStream(stream, cfg)
	if err != nil {
		return nil, err
	}
	times := decisionTimesUpTo(effectiveStream.DecisionTimes(), cfg.StopAfterDecision)
	rs := newRunState(effectiveStream, strat, cfg, len(times))
	for _, dt := range times {
		if err := rs.step(dt); err != nil {
			return rs.stepErrorResult(err), err
		}
	}
	if err := rs.finalizeOpenEpisodes(); err != nil {
		return nil, err
	}
	return rs.res, nil
}

func (rs *runState) stepErrorResult(err error) *RunResult {
	if rs.res.ConservationErr != nil && errors.Is(rs.res.ConservationErr, err) {
		return rs.res
	}
	return nil
}

func (rs *runState) rejectOrder(dt timeline.DecisionTime, date timeline.Date, req execution.OrderRequest, reason string) {
	rs.res.RejectedOrders = append(rs.res.RejectedOrders, RejectedOrder{
		DecisionTime:  dt,
		Date:          date,
		ClientOrderID: req.ClientOrderID,
		Symbol:        req.Symbol,
		Side:          req.Side,
		Reason:        reason,
	})
}

func (rs *runState) step(dt timeline.DecisionTime) error {
	explicitDate, err := rs.ingestStepFacts(dt)
	if err != nil {
		return err
	}
	ctxDate, acctDate := rs.computeDates(dt, explicitDate)
	if err := rs.accrueAndSettle(acctDate); err != nil {
		return err
	}
	if err := rs.applyStepActions(dt, ctxDate); err != nil {
		return err
	}
	rs.snapshotOpenMarks()
	rs.updateBarMarks()
	if err := rs.updateEntitlementMarks(); err != nil {
		return err
	}
	rs.groupStepBars()
	clear(rs.barFilledQtyTicks)
	if err := rs.autoCoverExpiredShorts(dt, acctDate); err != nil {
		return err
	}
	if err := rs.processQueuedOrders(dt, ctxDate); err != nil {
		return err
	}
	if err := rs.closeFlatEpisodes(ctxDate); err != nil {
		return err
	}
	if err := rs.invokeStrategy(dt, ctxDate); err != nil {
		return err
	}
	return rs.recordEquity(dt, ctxDate, acctDate)
}
