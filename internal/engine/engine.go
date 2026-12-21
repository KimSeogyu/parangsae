package engine

import (
	"errors"
	"fmt"
	"sort"
	"sync/atomic"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

var (
	ErrHoldoutSealed        = errors.New("engine: holdout window is physically sealed without prereg unlock token")
	ErrHoldoutTokenUsed     = errors.New("engine: holdout unlock token already consumed")
	ErrHoldoutTokenMismatch = errors.New("engine: holdout unlock token mismatch")
	ErrInvalidDelay         = errors.New("engine: fill delay must be >= 1 bar")
	ErrContextClosed        = errors.New("engine: CausalContext accessed outside OnDecision")
)

const (
	MaxMissingBarSessions = 5
	MaxGTCSessions        = 20
)

type HoldoutUnlockToken struct {
	PreregSHA256 string
	HypothesisID string
	consumed     atomic.Bool
}

type HoldoutSession struct {
	preregSHA256 string
	hypothesisID string
	closed       atomic.Bool
}

func NewHoldoutUnlockToken(preregSHA256, hypothesisID string) (*HoldoutUnlockToken, error) {
	if preregSHA256 == "" || hypothesisID == "" {
		return nil, ErrHoldoutSealed
	}
	return &HoldoutUnlockToken{
		PreregSHA256: preregSHA256,
		HypothesisID: hypothesisID,
	}, nil
}

func (t *HoldoutUnlockToken) OpenSession(preregSHA256, hypothesisID string) (*HoldoutSession, error) {
	if t == nil || t.PreregSHA256 == "" || t.HypothesisID == "" || preregSHA256 == "" || hypothesisID == "" {
		return nil, ErrHoldoutSealed
	}
	if t.PreregSHA256 != preregSHA256 || t.HypothesisID != hypothesisID {
		return nil, ErrHoldoutTokenMismatch
	}
	if !t.consumed.CompareAndSwap(false, true) {
		return nil, ErrHoldoutTokenUsed
	}
	return &HoldoutSession{
		preregSHA256: preregSHA256,
		hypothesisID: hypothesisID,
	}, nil
}

func (s *HoldoutSession) Close() {
	if s != nil {
		s.closed.Store(true)
	}
}

func HoldoutCutoff(d timeline.Date) timeline.DecisionTime {
	return timeline.NewDecisionTime(d.KSTDayStartMicros())
}

func BarOpenMicros(bar pit.MarketBar) timeline.UtcMicros {
	if bar.Market == instrument.MarketUS {
		return bar.Date.USMarketOpenMicros()
	}
	return bar.Date.KSTMarketOpenMicros()
}

func sideOrderRank(s ledger.Side) int {
	switch s {
	case ledger.SideSell:
		return 0
	case ledger.SideBuy:
		return 1
	default:
		return 2 + int(s)
	}
}

func CompareOrderRequests(a, b execution.OrderRequest) int {
	ra, rb := sideOrderRank(a.Side), sideOrderRank(b.Side)
	if ra != rb {
		if ra < rb {
			return -1
		}
		return 1
	}
	if a.Symbol != b.Symbol {
		if a.Symbol < b.Symbol {
			return -1
		}
		return 1
	}
	if a.ClientOrderID != b.ClientOrderID {
		if a.ClientOrderID < b.ClientOrderID {
			return -1
		}
		return 1
	}
	if a.Type != b.Type {
		if a.Type < b.Type {
			return -1
		}
		return 1
	}
	if a.LimitPrice.Ticks() != b.LimitPrice.Ticks() {
		if a.LimitPrice.Ticks() < b.LimitPrice.Ticks() {
			return -1
		}
		return 1
	}
	if a.Qty.Ticks() != b.Qty.Ticks() {
		if a.Qty.Ticks() < b.Qty.Ticks() {
			return -1
		}
		return 1
	}
	if a.TIF != b.TIF {
		if a.TIF < b.TIF {
			return -1
		}
		return 1
	}
	return 0
}

type RunConfig struct {
	Mode            execution.Mode
	InitialCash     fixed.Cash
	Costs           instrument.CostSchedule
	IdleCashRateBps fixed.Bps
	FillDelayBars   int
	HoldoutStart    timeline.Date
	AllowHoldout    bool
	UnlockToken     *HoldoutUnlockToken
	HoldoutSession  *HoldoutSession
	Accounting      ledger.LotAccounting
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
	ZeroBasisEntitlements map[string]bool
}

type CausalContext struct {
	decision     timeline.DecisionTime
	date         timeline.Date
	stream       *timeline.Stream
	stepFacts    []timeline.Causal[timeline.Fact]
	led          *ledger.Ledger
	latestBars   map[string]pit.MarketBar
	discIdx      *pit.DisclosureIndex
	pendingBySym map[string]int
	closed       bool
}

func (c *CausalContext) checkOpen() {
	if c == nil || c.closed {
		panic(ErrContextClosed)
	}
}

func (c *CausalContext) close() {
	c.closed = true
	c.stream = nil
	c.stepFacts = nil
	c.led = nil
	c.latestBars = nil
	c.discIdx = nil
	c.pendingBySym = nil
}

func (c *CausalContext) DecisionTime() timeline.DecisionTime {
	c.checkOpen()
	return c.decision
}

func (c *CausalContext) Date() timeline.Date {
	c.checkOpen()
	return c.date
}

func (c *CausalContext) Cash() fixed.Cash {
	c.checkOpen()
	return c.led.Cash
}

func (c *CausalContext) PendingCash() (fixed.Cash, error) {
	c.checkOpen()
	return c.led.PendingCash()
}

func (c *CausalContext) PositionQty(symbol string) fixed.Qty {
	c.checkOpen()
	if pos := c.led.Positions[symbol]; pos != nil {
		return pos.Qty
	}
	return fixed.Qty{}
}

func (c *CausalContext) Position(symbol string) (ledger.Position, bool) {
	c.checkOpen()
	pos := c.led.Positions[symbol]
	if pos == nil || pos.Qty.IsZero() {
		return ledger.Position{}, false
	}
	var lots []ledger.TaxLot
	if len(pos.Lots) > 0 {
		lots = make([]ledger.TaxLot, len(pos.Lots))
		copy(lots, pos.Lots)
	}
	return ledger.Position{
		Symbol:         pos.Symbol,
		Qty:            pos.Qty,
		Lots:           lots,
		CostBasisTicks: pos.CostBasisTicks,
	}, true
}

func (c *CausalContext) HeldSymbols() []string {
	c.checkOpen()
	if len(c.led.Positions) == 0 {
		return nil
	}
	out := make([]string, 0, len(c.led.Positions))
	for sym, pos := range c.led.Positions {
		if pos != nil && !pos.Qty.IsZero() {
			out = append(out, sym)
		}
	}
	sort.Strings(out)
	return out
}

func (c *CausalContext) HasPendingOrder(symbol string) bool {
	c.checkOpen()
	return c.pendingBySym[symbol] > 0
}

func (c *CausalContext) Ledger() *ledger.Ledger {
	c.checkOpen()
	return c.led.Clone()
}

func (c *CausalContext) StepFacts() []timeline.Causal[timeline.Fact] {
	c.checkOpen()
	out := make([]timeline.Causal[timeline.Fact], len(c.stepFacts))
	copy(out, c.stepFacts)
	return out
}

func (c *CausalContext) Facts() []timeline.Causal[timeline.Fact] {
	c.checkOpen()
	return c.stream.CausalSlice(c.decision)
}

func (c *CausalContext) LatestBar(symbol string) (pit.MarketBar, bool) {
	c.checkOpen()
	b, ok := c.latestBars[symbol]
	return b, ok
}

func (c *CausalContext) ActiveDisclosures() []pit.DisclosureRecord {
	c.checkOpen()
	return c.discIdx.Active()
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
	gtcBarsSeen        int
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

func rootSym(parent map[string]string, sym string) string {
	cur := sym
	for hops := 0; hops <= len(parent); hops++ {
		p, ok := parent[cur]
		if !ok || p == "" || p == cur {
			return cur
		}
		cur = p
	}
	return cur
}

func addChildSym(children map[string][]string, root, child string) {
	if root == "" || child == "" || root == child {
		return
	}
	for _, existing := range children[root] {
		if existing == child {
			return
		}
	}
	children[root] = append(children[root], child)
}

func episodeTotalQtyTicks(led *ledger.Ledger, root string, children []string) int64 {
	var sum int64
	if pos := led.Positions[root]; pos != nil {
		sum += pos.Qty.Ticks()
	}
	for _, ch := range children {
		if pos := led.Positions[ch]; pos != nil {
			sum += pos.Qty.Ticks()
		}
	}
	return sum
}

func episodeMTMTicks(led *ledger.Ledger, marks map[string]fixed.Price, root string, children []string) (int64, error) {
	var total int64
	addSym := func(sym string) error {
		pos := led.Positions[sym]
		if pos == nil || pos.Qty.IsZero() {
			return nil
		}
		mark, ok := marks[sym]
		if !ok {
			return fmt.Errorf("missing mark for %s", sym)
		}
		val, err := fixed.CalcNotional(mark, pos.Qty)
		if err != nil {
			return err
		}
		total, err = fixed.CheckedAdd(total, val.Ticks())
		return err
	}
	if err := addSym(root); err != nil {
		return 0, err
	}
	for _, ch := range children {
		if err := addSym(ch); err != nil {
			return 0, err
		}
	}
	return total, nil
}

func isKRXMarket(m instrument.Market) bool {
	return m == instrument.MarketKRXKOSPI || m == instrument.MarketKRXKOSDAQ
}

func isValidVerifiedCloseMark(bar pit.MarketBar) bool {
	if !bar.VerifiedRaw || bar.IsDelisted || bar.RawClose.IsZero() {
		return false
	}
	if isKRXMarket(bar.Market) && !instrument.IsOnKRXTickGrid(bar.RawClose, bar.Market, bar.Date) {
		return false
	}
	return true
}

func minPrice(a, b fixed.Price) fixed.Price {
	if a.Ticks() <= b.Ticks() {
		return a
	}
	return b
}

func maxPrice(a, b fixed.Price) fixed.Price {
	if a.Ticks() >= b.Ticks() {
		return a
	}
	return b
}

func validateOrderSubmission(ord execution.OrderRequest, seenIDs, delistedSyms map[string]bool, latestBars map[string]pit.MarketBar) string {
	if ord.ClientOrderID == "" {
		return "empty_client_order_id"
	}
	if seenIDs[ord.ClientOrderID] {
		return "duplicate_client_order_id"
	}
	seenIDs[ord.ClientOrderID] = true
	if ord.Symbol == "" {
		return "empty_symbol"
	}
	if delistedSyms[ord.Symbol] {
		return "delisted"
	}
	if ord.Side != ledger.SideBuy && ord.Side != ledger.SideSell {
		return "invalid_side"
	}
	if ord.Qty.Ticks() <= 0 {
		return "zero_qty"
	}
	effMarket := ord.Market
	if effMarket == 0 {
		if b, ok := latestBars[ord.Symbol]; ok {
			effMarket = b.Market
		}
	}
	if isKRXMarket(effMarket) && ord.Qty.Ticks()%fixed.Scale != 0 {
		return "fractional_krx_qty"
	}
	if ord.Type != execution.OrderMarket && ord.Type != execution.OrderLimit {
		return "invalid_order_type"
	}
	if ord.Type == execution.OrderLimit && ord.LimitPrice.Ticks() <= 0 {
		return "zero_limit_price"
	}
	if ord.Type == execution.OrderMarket && !ord.LimitPrice.IsZero() {
		return "market_order_with_limit_price"
	}
	if ord.ReduceOnly && ord.Side != ledger.SideSell {
		return "reduce_only_buy_forbidden"
	}
	return ""
}

func Run(stream *timeline.Stream, strat Strategy, cfg RunConfig) (*RunResult, error) {
	if err := cfg.Costs.Validate(); err != nil {
		return nil, err
	}
	if cfg.FillDelayBars < 1 {
		return nil, ErrInvalidDelay
	}
	effectiveStream := stream
	if cfg.AllowHoldout {
		if cfg.HoldoutStart.IsZero() {
			return nil, ErrHoldoutSealed
		}
		if cfg.HoldoutSession != nil {
			if cfg.HoldoutSession.preregSHA256 == "" || cfg.HoldoutSession.hypothesisID == "" {
				return nil, ErrHoldoutSealed
			}
			if cfg.HoldoutSession.closed.Load() {
				return nil, ErrHoldoutTokenUsed
			}
		} else if cfg.UnlockToken != nil {
			if cfg.UnlockToken.PreregSHA256 == "" || cfg.UnlockToken.HypothesisID == "" {
				return nil, ErrHoldoutSealed
			}
			sess, err := cfg.UnlockToken.OpenSession(cfg.UnlockToken.PreregSHA256, cfg.UnlockToken.HypothesisID)
			if err != nil {
				return nil, err
			}
			sess.Close()
		} else {
			return nil, ErrHoldoutSealed
		}
		effectiveStream = stream.FilterFrom(HoldoutCutoff(cfg.HoldoutStart))
	} else if !cfg.HoldoutStart.IsZero() {
		effectiveStream = stream.FilterBefore(HoldoutCutoff(cfg.HoldoutStart))
	}

	times := effectiveStream.DecisionTimes()
	led := ledger.New(cfg.InitialCash, cfg.Accounting)
	res := &RunResult{
		Mode:                  cfg.Mode,
		FinalLedger:           led,
		EquityCurve:           make([]EquityPoint, 0, len(times)),
		AllFillsVerifiedRaw:   true,
		Marks:                 make(map[string]fixed.Price),
		VerifiedMarks:         make(map[string]bool),
		ZeroBasisEntitlements: make(map[string]bool),
	}

	latestBars := make(map[string]pit.MarketBar)
	directBarMark := make(map[string]bool)
	delistedSyms := make(map[string]bool)
	seenOrderIDs := make(map[string]bool)
	entitlementSpecs := make(map[string]entitlementMarkSpec)
	discIdx := pit.NewDisclosureIndex()

	parentSym := make(map[string]string)
	childrenByRoot := make(map[string][]string)
	activeEpisodes := make(map[string]*symbolEpisode)

	var queued []pendingOrder
	var stepFactsBuf []timeline.Causal[timeline.Fact]
	var stepBars []pit.MarketBar
	var stepActions []ledger.CorpAction
	barBySym := make(map[string]pit.MarketBar)
	pendingBySym := make(map[string]int)

	cur := effectiveStream.Cursor()
	var prevDate timeline.Date
	missingBarLimit := max(MaxMissingBarSessions, cfg.FillDelayBars+4)

	for _, dt := range times {
		stepFactsBuf = stepFactsBuf[:0]
		stepBars = stepBars[:0]
		stepActions = stepActions[:0]
		var explicitDate timeline.Date

		for {
			cf, ok := cur.NextAt(dt)
			if !ok {
				break
			}
			stepFactsBuf = append(stepFactsBuf, cf)
			f := cf.Value()
			switch f.Kind {
			case timeline.FactBar:
				if bar, ok := f.Payload.(pit.MarketBar); ok {
					stepBars = append(stepBars, bar)
					latestBars[bar.Symbol] = bar
					if bar.IsDelisted {
						delistedSyms[bar.Symbol] = true
					}
					if isValidVerifiedCloseMark(bar) {
						res.Marks[bar.Symbol] = bar.RawClose
						res.VerifiedMarks[bar.Symbol] = true
						directBarMark[bar.Symbol] = true
						delete(res.ZeroBasisEntitlements, bar.Symbol)
					}
					if bar.Date.After(explicitDate) {
						explicitDate = bar.Date
					}
				}
			case timeline.FactDisclosure:
				if disc, ok := f.Payload.(pit.DisclosureRecord); ok {
					if err := discIdx.Add(disc); err != nil {
						return nil, err
					}
				}
			case timeline.FactCorpAction:
				if act, ok := f.Payload.(ledger.CorpAction); ok {
					stepActions = append(stepActions, act)
					if act.Date.After(explicitDate) {
						explicitDate = act.Date
					}
				}
			}
		}

		curDate := explicitDate
		if curDate.IsZero() {
			curDate = timeline.DateFromKSTMicros(dt.Micros())
		}
		if !prevDate.IsZero() && curDate.Before(prevDate) {
			curDate = prevDate
		}

		if !prevDate.IsZero() && curDate.After(prevDate) {
			days := curDate.DaysSince(prevDate)
			if err := led.AccrueIdleCashInterest(cfg.IdleCashRateBps, days); err != nil {
				return nil, err
			}
		}
		if err := led.SettlePending(curDate); err != nil {
			return nil, err
		}

		for _, act := range stepActions {
			beforeCash := led.Cash
			beforeDiv := led.DividendsEarned
			hadSymbolPos := false
			if pos := led.Positions[act.Symbol]; pos != nil && !pos.Qty.IsZero() {
				hadSymbolPos = true
			}
			hadEntPos := false
			if act.EntitlementSymbol != "" {
				if pos := led.Positions[act.EntitlementSymbol]; pos != nil && !pos.Qty.IsZero() {
					hadEntPos = true
				}
			}
			if err := led.ApplyCorpAction(act); err != nil {
				return nil, err
			}
			switch act.Kind {
			case ledger.CorpCashDividend:
				if hadSymbolPos {
					deltaDiv, err := fixed.CheckedSub(led.DividendsEarned.Ticks(), beforeDiv.Ticks())
					if err != nil {
						return nil, err
					}
					r := rootSym(parentSym, act.Symbol)
					if ep := activeEpisodes[r]; ep != nil {
						ep.netPnLTicks, err = fixed.CheckedAdd(ep.netPnLTicks, deltaDiv)
						if err != nil {
							return nil, err
						}
					}
				}
			case ledger.CorpSplit:
				if hadSymbolPos {
					deltaCash, err := fixed.CheckedSub(led.Cash.Ticks(), beforeCash.Ticks())
					if err != nil {
						return nil, err
					}
					r := rootSym(parentSym, act.Symbol)
					if ep := activeEpisodes[r]; ep != nil {
						ep.netPnLTicks, err = fixed.CheckedAdd(ep.netPnLTicks, deltaCash)
						if err != nil {
							return nil, err
						}
					}
				}
			case ledger.CorpRightsEntitlement:
				if act.EntitlementSymbol != "" && act.Symbol != "" {
					r := rootSym(parentSym, act.Symbol)
					if activeEpisodes[act.EntitlementSymbol] == nil && parentSym[act.EntitlementSymbol] == "" && act.EntitlementSymbol != r {
						parentSym[act.EntitlementSymbol] = r
						addChildSym(childrenByRoot, r, act.EntitlementSymbol)
					}
					entitlementSpecs[act.EntitlementSymbol] = entitlementMarkSpec{
						underlying: act.Symbol,
						subPrice:   act.CashPerShare,
					}
				}
			case ledger.CorpRightsExercise:
				if hadEntPos {
					outflow, err := fixed.CheckedSub(beforeCash.Ticks(), led.Cash.Ticks())
					if err != nil {
						return nil, err
					}
					uRoot := rootSym(parentSym, act.Symbol)
					if parentSym[act.EntitlementSymbol] == "" && act.EntitlementSymbol != uRoot {
						if epEnt := activeEpisodes[act.EntitlementSymbol]; epEnt != nil {
							if epUnder := activeEpisodes[uRoot]; epUnder != nil {
								epUnder.netPnLTicks, err = fixed.CheckedAdd(epUnder.netPnLTicks, epEnt.netPnLTicks)
								if err != nil {
									return nil, err
								}
								epUnder.entryCostTicks, err = fixed.CheckedAdd(epUnder.entryCostTicks, epEnt.entryCostTicks)
								if err != nil {
									return nil, err
								}
								if epEnt.entryDate.Before(epUnder.entryDate) {
									epUnder.entryDate = epEnt.entryDate
								}
							} else {
								epEnt.symbol = uRoot
								activeEpisodes[uRoot] = epEnt
							}
							delete(activeEpisodes, act.EntitlementSymbol)
						}
						parentSym[act.EntitlementSymbol] = uRoot
						addChildSym(childrenByRoot, uRoot, act.EntitlementSymbol)
					}
					r := rootSym(parentSym, act.EntitlementSymbol)
					if ep := activeEpisodes[r]; ep != nil {
						ep.netPnLTicks, err = fixed.CheckedSub(ep.netPnLTicks, outflow)
						if err != nil {
							return nil, err
						}
						ep.entryCostTicks, err = fixed.CheckedAdd(ep.entryCostTicks, outflow)
						if err != nil {
							return nil, err
						}
					}
					if led.Positions[act.EntitlementSymbol] == nil {
						delete(res.Marks, act.EntitlementSymbol)
						delete(res.VerifiedMarks, act.EntitlementSymbol)
						delete(res.ZeroBasisEntitlements, act.EntitlementSymbol)
						delete(directBarMark, act.EntitlementSymbol)
					}
				}
			case ledger.CorpDelist:
				delistedSyms[act.Symbol] = true
				if hadSymbolPos {
					deltaCash, err := fixed.CheckedSub(led.Cash.Ticks(), beforeCash.Ticks())
					if err != nil {
						return nil, err
					}
					r := rootSym(parentSym, act.Symbol)
					if ep := activeEpisodes[r]; ep != nil {
						ep.netPnLTicks, err = fixed.CheckedAdd(ep.netPnLTicks, deltaCash)
						if err != nil {
							return nil, err
						}
					}
				}
				if led.Positions[act.Symbol] == nil {
					delete(res.Marks, act.Symbol)
					delete(res.VerifiedMarks, act.Symbol)
					delete(res.ZeroBasisEntitlements, act.Symbol)
					delete(directBarMark, act.Symbol)
				}
			}
		}

		if len(entitlementSpecs) > 0 {
			for entSym, pos := range led.Positions {
				if pos == nil || pos.Qty.IsZero() || directBarMark[entSym] {
					continue
				}
				spec, ok := entitlementSpecs[entSym]
				if !ok {
					continue
				}
				if spec.subPrice.IsZero() {
					zeroMark, err := fixed.NewPrice(0)
					if err != nil {
						return nil, err
					}
					res.Marks[entSym] = zeroMark
					res.ZeroBasisEntitlements[entSym] = true
					delete(res.VerifiedMarks, entSym)
				} else if uMark, hasUnder := res.Marks[spec.underlying]; hasUnder {
					intrTicks := max(int64(0), uMark.Ticks()-spec.subPrice.Ticks())
					intrMark, err := fixed.NewPrice(intrTicks)
					if err != nil {
						return nil, err
					}
					res.Marks[entSym] = intrMark
					if res.VerifiedMarks[spec.underlying] {
						res.VerifiedMarks[entSym] = true
					} else {
						delete(res.VerifiedMarks, entSym)
					}
					delete(res.ZeroBasisEntitlements, entSym)
				}
			}
		}

		if len(queued) > 0 {
			clear(barBySym)
			for _, b := range stepBars {
				barBySym[b.Symbol] = b
			}
			nextQueued := queued[:0]
			for _, po := range queued {
				bar, hasBar := barBySym[po.req.Symbol]
				if delistedSyms[po.req.Symbol] {
					rejDate := curDate
					if hasBar {
						rejDate = bar.Date
					}
					res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
						DecisionTime:  dt,
						Date:          rejDate,
						ClientOrderID: po.req.ClientOrderID,
						Symbol:        po.req.Symbol,
						Side:          po.req.Side,
						Reason:        "delisted",
					})
					continue
				}
				if !hasBar {
					hasEligibleSessionBar := false
					for _, sb := range stepBars {
						if BarOpenMicros(sb) >= po.submittedAt.Micros() {
							hasEligibleSessionBar = true
							break
						}
					}
					if hasEligibleSessionBar && curDate.After(po.lastCheckedBarDate) {
						po.lastCheckedBarDate = curDate
						po.missingBarSessions++
						if po.missingBarSessions >= missingBarLimit {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          curDate,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "expired_missing_bar",
							})
							continue
						}
					}
					nextQueued = append(nextQueued, po)
					continue
				}
				if BarOpenMicros(bar) < po.submittedAt.Micros() {
					nextQueued = append(nextQueued, po)
					continue
				}
				po.missingBarSessions = 0
				po.lastCheckedBarDate = bar.Date
				po.barsRemaining--
				if po.barsRemaining > 0 {
					nextQueued = append(nextQueued, po)
					continue
				}
				if po.req.ReduceOnly {
					if po.req.Side != ledger.SideSell {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "reduce_only_buy_forbidden",
						})
						continue
					}
					pos := led.Positions[po.req.Symbol]
					if pos == nil || pos.Qty.IsZero() {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "reduce_only_no_position",
						})
						continue
					}
					if po.req.Qty.Ticks() > pos.Qty.Ticks() {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "reduce_only_exceeds_position",
						})
						continue
					}
				}

				isBuy := po.req.Side == ledger.SideBuy
				hyg := pit.CheckKRXBarHygiene(bar, isBuy)
				if hyg != pit.HygieneOK {
					if po.req.Type == execution.OrderLimit && po.req.TIF == execution.TIFGTC &&
						(hyg == pit.HygieneHalted || hyg == pit.HygieneLimitUpLock || hyg == pit.HygieneLimitDownLock) {
						if isKRXMarket(bar.Market) && !instrument.IsOnKRXTickGrid(po.req.LimitPrice, bar.Market, bar.Date) {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "limit_price_off_tick_grid",
							})
							continue
						}
						po.gtcBarsSeen++
						if po.gtcBarsSeen >= MaxGTCSessions {
							res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
								DecisionTime:  dt,
								Date:          bar.Date,
								ClientOrderID: po.req.ClientOrderID,
								Symbol:        po.req.Symbol,
								Side:          po.req.Side,
								Reason:        "expired_gtc_ttl",
							})
							continue
						}
						po.barsRemaining = 1
						nextQueued = append(nextQueued, po)
						continue
					}
					res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
						DecisionTime:  dt,
						Date:          bar.Date,
						ClientOrderID: po.req.ClientOrderID,
						Symbol:        po.req.Symbol,
						Side:          po.req.Side,
						Reason:        hyg.String(),
					})
					continue
				}

				var fillPrice fixed.Price
				var err error
				if po.req.Type == execution.OrderLimit {
					if isKRXMarket(bar.Market) && !instrument.IsOnKRXTickGrid(po.req.LimitPrice, bar.Market, bar.Date) {
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "limit_price_off_tick_grid",
						})
						continue
					}
					reachable := false
					if isBuy {
						reachable = bar.RawLow.Ticks() <= po.req.LimitPrice.Ticks()
					} else {
						reachable = bar.RawHigh.Ticks() >= po.req.LimitPrice.Ticks()
					}
					if !reachable {
						if po.req.TIF == execution.TIFGTC {
							po.gtcBarsSeen++
							if po.gtcBarsSeen >= MaxGTCSessions {
								res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
									DecisionTime:  dt,
									Date:          bar.Date,
									ClientOrderID: po.req.ClientOrderID,
									Symbol:        po.req.Symbol,
									Side:          po.req.Side,
									Reason:        "expired_gtc_ttl",
								})
								continue
							}
							po.barsRemaining = 1
							nextQueued = append(nextQueued, po)
							continue
						}
						res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
							DecisionTime:  dt,
							Date:          bar.Date,
							ClientOrderID: po.req.ClientOrderID,
							Symbol:        po.req.Symbol,
							Side:          po.req.Side,
							Reason:        "limit_not_reached",
						})
						continue
					}
					if isBuy {
						rawBase := minPrice(bar.RawOpen, po.req.LimitPrice)
						slipped, slipErr := fixed.ApplySlippage(rawBase, cfg.Costs.SlippageBps, true)
						if slipErr != nil {
							return nil, slipErr
						}
						fillPrice = minPrice(slipped, po.req.LimitPrice)
					} else {
						rawBase := maxPrice(bar.RawOpen, po.req.LimitPrice)
						slipped, slipErr := fixed.ApplySlippage(rawBase, cfg.Costs.SlippageBps, false)
						if slipErr != nil {
							return nil, slipErr
						}
						fillPrice = maxPrice(slipped, po.req.LimitPrice)
					}
				} else {
					fillPrice, err = fixed.ApplySlippage(bar.RawOpen, cfg.Costs.SlippageBps, isBuy)
					if err != nil {
						return nil, err
					}
				}

				notional, err := fixed.CalcNotional(fillPrice, po.req.Qty)
				if err != nil {
					return nil, err
				}
				feeBps := cfg.Costs.SellFeeBps
				if isBuy {
					feeBps = cfg.Costs.BuyFeeBps
				}
				fee, err := notional.FeeCeil(feeBps)
				if err != nil {
					return nil, err
				}
				tax, _ := fixed.NewNotional(0)
				if !isBuy {
					tax, err = notional.FeeCeil(cfg.Costs.SellTaxBpsForMarket(bar.Market, bar.Date))
					if err != nil {
						return nil, err
					}
				}
				settleDate := bar.Date
				if !isBuy {
					if bar.Market == instrument.MarketUS {
						settleDate = instrument.AddNYSETradingDays(bar.Date, 1)
					} else {
						settleDate = instrument.AddKRXTradingDays(bar.Date, 2)
					}
				}
				ev := ledger.FillEvent{
					Date:       bar.Date,
					SettleDate: settleDate,
					Symbol:     po.req.Symbol,
					Side:       po.req.Side,
					Qty:        po.req.Qty,
					Price:      fillPrice,
					Fee:        fee,
					Tax:        tax,
				}
				if err := led.ApplyFill(ev); err != nil {
					res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
						DecisionTime:  dt,
						Date:          bar.Date,
						ClientOrderID: po.req.ClientOrderID,
						Symbol:        po.req.Symbol,
						Side:          po.req.Side,
						Reason:        err.Error(),
					})
					continue
				}
				res.Fills = append(res.Fills, ev)
				res.FillDecisionTimes = append(res.FillDecisionTimes, dt)
				res.AllFillsVerifiedRaw = res.AllFillsVerifiedRaw && bar.VerifiedRaw

				r := rootSym(parentSym, po.req.Symbol)
				totalCost, err := fixed.CheckedAdd(fee.Ticks(), tax.Ticks())
				if err != nil {
					return nil, err
				}
				if isBuy {
					ep := activeEpisodes[r]
					if ep == nil {
						ep = &symbolEpisode{
							symbol:    r,
							entryDate: bar.Date,
						}
						activeEpisodes[r] = ep
					}
					outflow, err := fixed.CheckedAdd(notional.Ticks(), totalCost)
					if err != nil {
						return nil, err
					}
					ep.entryCostTicks, err = fixed.CheckedAdd(ep.entryCostTicks, outflow)
					if err != nil {
						return nil, err
					}
					ep.netPnLTicks, err = fixed.CheckedSub(ep.netPnLTicks, outflow)
					if err != nil {
						return nil, err
					}
				} else {
					ep := activeEpisodes[r]
					if ep != nil {
						netProceeds, err := fixed.CheckedSub(notional.Ticks(), totalCost)
						if err != nil {
							return nil, err
						}
						ep.netPnLTicks, err = fixed.CheckedAdd(ep.netPnLTicks, netProceeds)
						if err != nil {
							return nil, err
						}
						ep.exitDate = bar.Date
					}
				}
			}
			for i := len(nextQueued); i < len(queued); i++ {
				queued[i] = pendingOrder{}
			}
			queued = nextQueued
		}

		if len(activeEpisodes) > 0 {
			var closedRoots []string
			for r := range activeEpisodes {
				if episodeTotalQtyTicks(led, r, childrenByRoot[r]) == 0 {
					closedRoots = append(closedRoots, r)
				}
			}
			if len(closedRoots) > 0 {
				sort.Strings(closedRoots)
				for _, r := range closedRoots {
					ep := activeEpisodes[r]
					entryCost, err := fixed.NewNotional(ep.entryCostTicks)
					if err != nil {
						return nil, err
					}
					res.TradePnLs = append(res.TradePnLs, TradePnL{
						EntryDate: ep.entryDate,
						ExitDate:  curDate,
						Symbol:    r,
						NetPnL:    fixed.NewCash(ep.netPnLTicks),
						EntryCost: entryCost,
						Closed:    true,
					})
					delete(activeEpisodes, r)
				}
			}
		}

		clear(pendingBySym)
		for _, po := range queued {
			pendingBySym[po.req.Symbol]++
		}

		ctx := CausalContext{
			decision:     dt,
			date:         curDate,
			stream:       effectiveStream,
			stepFacts:    stepFactsBuf,
			led:          led,
			latestBars:   latestBars,
			discIdx:      discIdx,
			pendingBySym: pendingBySym,
		}
		orders, err := invokeOnDecision(strat, &ctx)
		if err != nil {
			return nil, fmt.Errorf("strategy %s at %d: %w", strat.Name(), dt.Micros(), err)
		}
		if len(orders) > 0 {
			canonical := make([]execution.OrderRequest, len(orders))
			copy(canonical, orders)
			sort.SliceStable(canonical, func(i, j int) bool {
				return CompareOrderRequests(canonical[i], canonical[j]) < 0
			})
			res.Decisions = append(res.Decisions, DecisionRecord{
				DecisionTime: dt,
				Orders:       canonical,
			})
			for _, ord := range canonical {
				if reason := validateOrderSubmission(ord, seenOrderIDs, delistedSyms, latestBars); reason != "" {
					res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
						DecisionTime:  dt,
						Date:          curDate,
						ClientOrderID: ord.ClientOrderID,
						Symbol:        ord.Symbol,
						Side:          ord.Side,
						Reason:        reason,
					})
					continue
				}
				queued = append(queued, pendingOrder{
					req:           ord,
					submittedAt:   dt,
					submittedDate: curDate,
					barsRemaining: cfg.FillDelayBars,
				})
			}
		}

		if err := led.VerifyConservation(res.Marks); err != nil {
			res.ConservationErr = err
			return res, err
		}
		eq, err := led.Equity(res.Marks)
		if err != nil {
			return nil, err
		}
		pend, err := led.PendingCash()
		if err != nil {
			return nil, err
		}
		res.EquityCurve = append(res.EquityCurve, EquityPoint{
			Date:         curDate,
			DecisionTime: dt,
			Equity:       eq,
			Cash:         led.Cash,
			PendingCash:  pend,
		})
		prevDate = curDate
	}

	if len(activeEpisodes) > 0 {
		openRoots := make([]string, 0, len(activeEpisodes))
		for r := range activeEpisodes {
			openRoots = append(openRoots, r)
		}
		sort.Strings(openRoots)
		for _, r := range openRoots {
			ep := activeEpisodes[r]
			mtmTicks, err := episodeMTMTicks(led, res.Marks, r, childrenByRoot[r])
			if err != nil {
				return nil, err
			}
			netTicks, err := fixed.CheckedAdd(ep.netPnLTicks, mtmTicks)
			if err != nil {
				return nil, err
			}
			entryCost, err := fixed.NewNotional(ep.entryCostTicks)
			if err != nil {
				return nil, err
			}
			res.TradePnLs = append(res.TradePnLs, TradePnL{
				EntryDate: ep.entryDate,
				ExitDate:  prevDate,
				Symbol:    r,
				NetPnL:    fixed.NewCash(netTicks),
				EntryCost: entryCost,
				Closed:    false,
			})
		}
	}

	return res, nil
}
