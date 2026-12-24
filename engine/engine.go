// Package engine provides the deterministic fixed-point backtest runner and result types.
package engine

import (
	"errors"

	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	intengine "github.com/KimSeogyu/parangsae/internal/engine"
	intexecution "github.com/KimSeogyu/parangsae/internal/execution"
	intledger "github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/strategy"
	"github.com/KimSeogyu/parangsae/timeline"
)

var (
	// ErrPerpUnsupported indicates an order for a perpetual future, which Run refuses.
	ErrPerpUnsupported = intengine.ErrPerpUnsupported

	// ErrForeignCurrency indicates an order in another currency than the account of Config.Costs.
	ErrForeignCurrency = intengine.ErrForeignCurrency
)

// EquityPoint records portfolio mark-to-market equity at a single decision step.
type EquityPoint = intengine.EquityPoint

// FillEvent records an executed fill applied to the accounting ledger.
type FillEvent = intledger.FillEvent

// RejectedOrder records an order rejected during submission or execution.
type RejectedOrder = intengine.RejectedOrder

// TradePnL records realized or terminal mark-to-market PnL for a trade episode.
type TradePnL = intengine.TradePnL

// Config configures a deterministic fixed-point backtest run.
type Config struct {
	// InitialCash is the starting settled cash in 10^8 fixed-point ticks.
	InitialCash fixed.Cash

	// Costs configures explicit fee, slippage, and tax schedules.
	Costs instrument.CostSchedule

	// LiquidityPolicy selects volume participation capping or ETF LP liquidity, which has no fill
	// size limit and which court.TrackAlpha refuses.
	LiquidityPolicy instrument.LiquidityPolicy

	// IdleCashRateBps is the annualized risk-free rate applied to idle cash.
	IdleCashRateBps fixed.Bps

	// FillDelayBars is the minimum causal bar delay before order execution (>= 1).
	FillDelayBars int

	// MaxParticipationBps caps per-bar fills as a fraction of bar volume (0 = 100% of bar volume).
	MaxParticipationBps fixed.Bps

	// AllowShort enables short selling with locate and margin rules.
	AllowShort bool

	// HoldoutStart seals observations on or after HoldoutStart during dev runs.
	HoldoutStart timeline.Date

	// Accounting selects tax-lot accounting (0=default FIFO, 1=FIFO, 2=AvgCost).
	Accounting int
}

func defaultCosts(market instrument.Market) instrument.CostSchedule {
	switch market {
	case instrument.MarketUS:
		return instrument.DefaultUSSchedule()
	case instrument.MarketCryptoSpot:
		return instrument.DefaultCryptoSpotSchedule()
	case instrument.MarketCryptoPerp:
		return instrument.DefaultCryptoPerpSchedule()
	default:
		return instrument.DefaultKRXSchedule(market)
	}
}

// DefaultConfig returns a standard backtest Config with the default cost schedule of market and
// fills capped at 10% of the bar volume.
func DefaultConfig(market instrument.Market) Config {
	initCash, _ := fixed.CashFromInt(100_000_000)
	return Config{
		InitialCash:         initCash,
		Costs:               defaultCosts(market),
		LiquidityPolicy:     instrument.DefaultLiquidityPolicy(market),
		IdleCashRateBps:     fixed.NewBps(300),
		FillDelayBars:       1,
		MaxParticipationBps: fixed.NewBps(1000),
	}
}

// Result wraps the completed engine run output with read-only accessors.
type Result struct {
	raw *intengine.RunResult
}

// FinalEquity returns the ending mark-to-market equity in 10^8 fixed-point ticks.
func (r *Result) FinalEquity() (fixed.Cash, error) {
	if r == nil || r.raw == nil {
		return fixed.Cash{}, errors.New("engine: nil result")
	}
	if n := len(r.raw.EquityCurve); n > 0 {
		return r.raw.EquityCurve[n-1].Equity, nil
	}
	if r.raw.FinalLedger != nil {
		return r.raw.FinalLedger.Equity(r.raw.Marks)
	}
	return fixed.Cash{}, nil
}

// EquityCurve returns the chronological equity curve across decision steps.
func (r *Result) EquityCurve() []EquityPoint {
	if r == nil || r.raw == nil {
		return nil
	}
	return r.raw.EquityCurve
}

// Fills returns all executed fill events in chronological order.
func (r *Result) Fills() []FillEvent {
	if r == nil || r.raw == nil {
		return nil
	}
	return r.raw.Fills
}

// RejectedOrders returns all orders rejected during validation or execution.
func (r *Result) RejectedOrders() []RejectedOrder {
	if r == nil || r.raw == nil {
		return nil
	}
	return r.raw.RejectedOrders
}

// TradePnLs returns closed and terminal-marked trade episodes.
func (r *Result) TradePnLs() []TradePnL {
	if r == nil || r.raw == nil {
		return nil
	}
	return r.raw.TradePnLs
}

// ConservationErr returns any ledger conservation violation detected during the run.
func (r *Result) ConservationErr() error {
	if r == nil || r.raw == nil {
		return nil
	}
	return r.raw.ConservationErr
}

// InternalResult returns the underlying internal RunResult pointer.
func (r *Result) InternalResult() *intengine.RunResult {
	if r == nil {
		return nil
	}
	return r.raw
}

// Run executes strat causally over stream using cfg in backtest mode. The account is kept in the currency of
// cfg.Costs.Market. An order for a perpetual future or in another currency ends the run with
// ErrPerpUnsupported or ErrForeignCurrency.
func Run(stream *timeline.Stream, strat strategy.Strategy, cfg Config) (*Result, error) {
	if stream == nil {
		return nil, errors.New("engine: nil stream")
	}
	if strat == nil {
		return nil, errors.New("engine: nil strategy")
	}
	runCfg := intengine.RunConfig{
		Mode:                intexecution.ModeBacktest,
		InitialCash:         cfg.InitialCash,
		Costs:               cfg.Costs,
		LiquidityPolicy:     cfg.LiquidityPolicy,
		IdleCashRateBps:     cfg.IdleCashRateBps,
		FillDelayBars:       cfg.FillDelayBars,
		MaxParticipationBps: cfg.MaxParticipationBps,
		AllowShort:          cfg.AllowShort,
		HoldoutStart:        cfg.HoldoutStart,
		Accounting:          intledger.LotAccounting(cfg.Accounting),
	}
	res, err := intengine.Run(stream, ToEngineStrategy(strat), runCfg)
	if res == nil {
		return nil, err
	}
	return &Result{raw: res}, err
}
