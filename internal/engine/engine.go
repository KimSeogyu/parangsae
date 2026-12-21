package engine

import (
	"errors"
	"fmt"
	"sort"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
	"parangsae/internal/pit"
	"parangsae/internal/timeline"
)

var (
	ErrHoldoutSealed    = errors.New("engine: holdout window is physically sealed without prereg unlock token")
	ErrHoldoutTokenUsed = errors.New("engine: holdout unlock token already consumed")
	ErrInvalidDelay     = errors.New("engine: fill delay must be >= 1 bar")
)

type HoldoutUnlockToken struct {
	PreregSHA256 string
	HypothesisID string
	consumed     bool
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

type RunConfig struct {
	Mode            execution.Mode
	InitialCash     fixed.Cash
	Costs           instrument.CostSchedule
	IdleCashRateBps fixed.Bps
	FillDelayBars   int
	HoldoutStart    timeline.Date
	AllowHoldout    bool
	UnlockToken     *HoldoutUnlockToken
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
	Date   timeline.Date
	Symbol string
	Side   ledger.Side
	Reason string
}

type TradePnL struct {
	EntryDate timeline.Date
	ExitDate  timeline.Date
	Symbol    string
	NetPnL    fixed.Cash
	EntryCost fixed.Notional
}

type DecisionRecord struct {
	DecisionTime timeline.DecisionTime
	Orders       []execution.OrderRequest
}

type RunResult struct {
	Mode            execution.Mode
	FinalLedger     *ledger.Ledger
	EquityCurve     []EquityPoint
	Fills           []ledger.FillEvent
	RejectedOrders  []RejectedOrder
	Decisions       []DecisionRecord
	TradePnLs       []TradePnL
	ConservationErr error
	Marks           map[string]fixed.Price
}

type CausalContext struct {
	decision    timeline.DecisionTime
	date        timeline.Date
	stream      *timeline.Stream
	ledgerSnap  *ledger.Ledger
	latestBars  map[string]pit.MarketBar
	disclosures []pit.DisclosureRecord
}

func (c *CausalContext) DecisionTime() timeline.DecisionTime { return c.decision }
func (c *CausalContext) Date() timeline.Date                 { return c.date }
func (c *CausalContext) Ledger() *ledger.Ledger              { return c.ledgerSnap.Clone() }
func (c *CausalContext) Facts() []timeline.Causal[timeline.Fact] {
	return c.stream.CausalSlice(c.decision)
}
func (c *CausalContext) LatestBar(symbol string) (pit.MarketBar, bool) {
	b, ok := c.latestBars[symbol]
	return b, ok
}
func (c *CausalContext) ActiveDisclosures() []pit.DisclosureRecord {
	return pit.ResolveDisclosuresAt(c.disclosures, c.decision)
}

type Strategy interface {
	Name() string
	OnDecision(ctx *CausalContext) ([]execution.OrderRequest, error)
}

type pendingOrder struct {
	req           execution.OrderRequest
	barsRemaining int
}

type entitlementMarkSpec struct {
	underlying string
	subPrice   fixed.Price
}

func Run(stream *timeline.Stream, strat Strategy, cfg RunConfig) (*RunResult, error) {
	if err := cfg.Costs.Validate(); err != nil {
		return nil, err
	}
	if cfg.FillDelayBars < 1 {
		return nil, ErrInvalidDelay
	}
	effectiveStream := stream
	if !cfg.HoldoutStart.IsZero() {
		cutoff := timeline.NewDecisionTime(cfg.HoldoutStart.KSTMarketOpenMicros())
		if !cfg.AllowHoldout {
			effectiveStream = stream.FilterBefore(cutoff)
		} else {
			if cfg.UnlockToken == nil || cfg.UnlockToken.PreregSHA256 == "" {
				return nil, ErrHoldoutSealed
			}
			if cfg.UnlockToken.consumed {
				return nil, ErrHoldoutTokenUsed
			}
			cfg.UnlockToken.consumed = true
		}
	}

	led := ledger.New(cfg.InitialCash, cfg.Accounting)
	res := &RunResult{
		Mode:        cfg.Mode,
		FinalLedger: led,
		Marks:       make(map[string]fixed.Price),
	}
	latestBars := make(map[string]pit.MarketBar)
	directBarMark := make(map[string]bool)
	entitlementSpecs := make(map[string]entitlementMarkSpec)
	var allDisclosures []pit.DisclosureRecord
	var queued []pendingOrder
	openCostBySym := make(map[string]fixed.Notional)
	openDateBySym := make(map[string]timeline.Date)

	times := effectiveStream.DecisionTimes()
	cursorIdx := 0
	var prevDate timeline.Date

	for _, dt := range times {
		causalFacts := effectiveStream.CausalSlice(dt)
		var stepBars []pit.MarketBar
		var stepActions []ledger.CorpAction
		var curDate timeline.Date
		for cursorIdx < len(causalFacts) {
			f := causalFacts[cursorIdx].Value()
			cursorIdx++
			switch f.Kind {
			case timeline.FactBar:
				if bar, ok := f.Payload.(pit.MarketBar); ok {
					stepBars = append(stepBars, bar)
					latestBars[bar.Symbol] = bar
					if !bar.RawClose.IsZero() {
						res.Marks[bar.Symbol] = bar.RawClose
						directBarMark[bar.Symbol] = true
					}
					if bar.Date.After(curDate) {
						curDate = bar.Date
					}
				}
			case timeline.FactDisclosure:
				if disc, ok := f.Payload.(pit.DisclosureRecord); ok {
					allDisclosures = append(allDisclosures, disc)
				}
			case timeline.FactCorpAction:
				if act, ok := f.Payload.(ledger.CorpAction); ok {
					stepActions = append(stepActions, act)
					if act.Date.After(curDate) {
						curDate = act.Date
					}
				}
			}
		}

		if !curDate.IsZero() {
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
				if err := led.ApplyCorpAction(act); err != nil {
					return nil, err
				}
				if act.Kind == ledger.CorpRightsEntitlement && act.EntitlementSymbol != "" {
					entitlementSpecs[act.EntitlementSymbol] = entitlementMarkSpec{
						underlying: act.Symbol,
						subPrice:   act.CashPerShare,
					}
				}
			}
		}

		barBySym := make(map[string]pit.MarketBar, len(stepBars))
		for _, b := range stepBars {
			barBySym[b.Symbol] = b
		}
		var nextQueued []pendingOrder
		for _, po := range queued {
			bar, hasBar := barBySym[po.req.Symbol]
			if !hasBar {
				nextQueued = append(nextQueued, po)
				continue
			}
			po.barsRemaining--
			if po.barsRemaining > 0 {
				nextQueued = append(nextQueued, po)
				continue
			}
			isBuy := po.req.Side == ledger.SideBuy
			hyg := pit.CheckKRXBarHygiene(bar, isBuy)
			if hyg != pit.HygieneOK {
				res.RejectedOrders = append(res.RejectedOrders, RejectedOrder{
					Date:   bar.Date,
					Symbol: po.req.Symbol,
					Side:   po.req.Side,
					Reason: hyg.String(),
				})
				continue
			}
			fillPrice, err := fixed.ApplySlippage(bar.RawOpen, cfg.Costs.SlippageBps, isBuy)
			if err != nil {
				return nil, err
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
			beforeRealized := led.RealizedPnL
			beforeFees := led.FeesPaid
			beforeTaxes := led.TaxesPaid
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
					Date:   bar.Date,
					Symbol: po.req.Symbol,
					Side:   po.req.Side,
					Reason: err.Error(),
				})
				continue
			}
			res.Fills = append(res.Fills, ev)
			if isBuy {
				openCostBySym[po.req.Symbol] = notional
				openDateBySym[po.req.Symbol] = bar.Date
			} else {
				deltaReal := led.RealizedPnL.Ticks() - beforeRealized.Ticks()
				deltaFee := led.FeesPaid.Ticks() - beforeFees.Ticks()
				deltaTax := led.TaxesPaid.Ticks() - beforeTaxes.Ticks()
				netPnL := deltaReal - deltaFee - deltaTax
				res.TradePnLs = append(res.TradePnLs, TradePnL{
					EntryDate: openDateBySym[po.req.Symbol],
					ExitDate:  bar.Date,
					Symbol:    po.req.Symbol,
					NetPnL:    fixed.NewCash(netPnL),
					EntryCost: openCostBySym[po.req.Symbol],
				})
			}
		}
		queued = nextQueued

		ctx := &CausalContext{
			decision:    dt,
			date:        curDate,
			stream:      effectiveStream,
			ledgerSnap:  led.Clone(),
			latestBars:  copyBars(latestBars),
			disclosures: append([]pit.DisclosureRecord(nil), allDisclosures...),
		}
		orders, err := strat.OnDecision(ctx)
		if err != nil {
			return nil, fmt.Errorf("strategy %s at %d: %w", strat.Name(), dt.Micros(), err)
		}
		if len(orders) > 0 {
			res.Decisions = append(res.Decisions, DecisionRecord{
				DecisionTime: dt,
				Orders:       append([]execution.OrderRequest(nil), orders...),
			})
			for _, ord := range orders {
				queued = append(queued, pendingOrder{
					req:           ord,
					barsRemaining: cfg.FillDelayBars,
				})
			}
		}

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
			} else if uMark, hasUnder := res.Marks[spec.underlying]; hasUnder {
				intrTicks := max(0, uMark.Ticks()-spec.subPrice.Ticks())
				intrMark, err := fixed.NewPrice(intrTicks)
				if err != nil {
					return nil, err
				}
				res.Marks[entSym] = intrMark
			}
		}

		if err := led.VerifyConservation(res.Marks); err != nil {
			res.ConservationErr = err
			return res, err
		}
		if !curDate.IsZero() {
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
	}

	sort.Slice(res.EquityCurve, func(i, j int) bool {
		return res.EquityCurve[i].DecisionTime.Micros() < res.EquityCurve[j].DecisionTime.Micros()
	})
	return res, nil
}

func copyBars(src map[string]pit.MarketBar) map[string]pit.MarketBar {
	dst := make(map[string]pit.MarketBar, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}
