package parangsae

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/signal"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

// Causal wraps a point-in-time value sealed at AvailableTs.
type Causal[T any] interface {
	AvailableTs() int64
	Value() T
	sealCausal()
}

// CausalFact wraps a causal market Fact with its interner context.
type CausalFact interface {
	Causal[Fact]
	unwrapFact() timeline.Causal[timeline.Fact]
	interner() spec.InstrumentInterner
}

// SignalOperator evaluates streaming causal facts into quantized instrument values.
type SignalOperator interface {
	Step(ev CausalFact) error
	Ready() bool
	Value(availUs int64) (Causal[map[InstrumentID]string], error)
	CanonicalSpec() string
	unwrapOperator() signal.CausalOperator
}

// VolTargetConfig configures volatility-targeted cross-sectional portfolio weights.
type VolTargetConfig struct {
	TargetVolBps, MaxWeightBps, MaxGrossBps int
	MaxAge                                  time.Duration
}

// Regime4AxisConfig configures the four-axis macro and carry regime classifier.
type Regime4AxisConfig struct {
	MinDwellDays, HamiltonP00Bps, HamiltonP11Bps                            int
	HamiltonLowSigmaMultBps, HamiltonHighSigmaMultBps                       int
	HamiltonInitialSigmaBps, HamiltonSigmaFloorBps, HamiltonSigmaCeilingBps int
	HamiltonBaselineWindow, RVShortWindow, RVLongWindow                     int
	ERShortWindow, ERLongWindow, DrawdownWindow, CorrWindow                 int
	InflationCorrBps, RiskOffBTCStockBps                                    int
	CarryRichAPRBps, CarryNeutralFloorAPRBps                                int
	EquityID, BondID, BTCID                                                 InstrumentID
	FundingIDs                                                              []InstrumentID
	FundingPeriodsPerYear                                                   int
	VIXSeries, VIX3MSeries                                                  string
}

type causalValue[T any] struct {
	availUs int64
	val     T
}

func (c causalValue[T]) AvailableTs() int64 { return c.availUs }
func (c causalValue[T]) Value() T           { return c.val }
func (causalValue[T]) sealCausal()          {}

type facadeCausalFact struct {
	raw  timeline.Causal[timeline.Fact]
	fact Fact
	in   spec.InstrumentInterner
}

func (c *facadeCausalFact) AvailableTs() int64                         { return c.raw.AvailableTs() }
func (c *facadeCausalFact) Value() Fact                                { return c.fact }
func (*facadeCausalFact) sealCausal()                                  {}
func (c *facadeCausalFact) unwrapFact() timeline.Causal[timeline.Fact] { return c.raw }
func (c *facadeCausalFact) interner() spec.InstrumentInterner          { return c.in }

type sigOpWrapper struct{ op signal.CausalOperator }

func (w *sigOpWrapper) Step(ev CausalFact) error {
	if ev == nil {
		return signal.ErrInvalidConfig
	}
	return w.op.Step(ev.unwrapFact(), ev.interner())
}
func (w *sigOpWrapper) Ready() bool                           { return w.op.Ready() }
func (w *sigOpWrapper) CanonicalSpec() string                 { return w.op.CanonicalSpec() }
func (w *sigOpWrapper) unwrapOperator() signal.CausalOperator { return w.op }

func (w *sigOpWrapper) Value(availUs int64) (Causal[map[InstrumentID]string], error) {
	qv, err := w.op.QuantizedValue(availUs, fixed.RoundTrunc)
	if err != nil {
		return nil, err
	}
	out := make(map[InstrumentID]string)
	qv.Value().Range(func(_ uint32, id spec.InstrumentID, val fixed.Int128) bool {
		out[fromSpecID(id)] = val.String()
		return true
	})
	c := causalValue[map[InstrumentID]string]{qv.AvailableTs(), out}
	c.sealCausal()
	return c, nil
}

func wrapSigOp(op signal.CausalOperator, err error) (SignalOperator, error) {
	if err != nil {
		return nil, err
	}
	return &sigOpWrapper{op: op}, nil
}

// NewSMAOperator constructs a simple moving average SignalOperator.
func NewSMAOperator(window int) (SignalOperator, error) { return wrapSigOp(signal.NewSMA(window)) }

// NewEMAOperator constructs an exponential moving average SignalOperator.
func NewEMAOperator(window int) (SignalOperator, error) { return wrapSigOp(signal.NewEMA(window)) }

// NewVolOperator constructs an annualized realized volatility SignalOperator.
func NewVolOperator(window, periodsPerYear int) (SignalOperator, error) {
	return wrapSigOp(signal.NewVol(window, periodsPerYear))
}

// NewFundingCarryOperator constructs an annualized funding carry SignalOperator.
func NewFundingCarryOperator(window, periodsPerYear int, maxAge time.Duration) (SignalOperator, error) {
	return wrapSigOp(signal.NewFundingCarry(window, periodsPerYear, maxAge))
}

// NewCSRankOperator constructs a cross-sectional rank SignalOperator.
func NewCSRankOperator(src SignalOperator, maxAge time.Duration) (SignalOperator, error) {
	if src == nil {
		return nil, signal.ErrInvalidConfig
	}
	return wrapSigOp(signal.NewCSRank(src.unwrapOperator(), maxAge))
}

// NewCSZScoreOperator constructs a cross-sectional z-score SignalOperator.
func NewCSZScoreOperator(src SignalOperator, maxAge time.Duration) (SignalOperator, error) {
	if src == nil {
		return nil, signal.ErrInvalidConfig
	}
	return wrapSigOp(signal.NewCSZScore(src.unwrapOperator(), maxAge))
}

// NewWinsorizeOperator constructs a cross-sectional winsorization SignalOperator.
func NewWinsorizeOperator(src SignalOperator, limitBps int, maxAge time.Duration) (SignalOperator, error) {
	if src == nil {
		return nil, signal.ErrInvalidConfig
	}
	bps, err := fixed.NewBps(int64(limitBps))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", signal.ErrInvalidConfig, err)
	}
	return wrapSigOp(signal.NewWinsorize(src.unwrapOperator(), bps, maxAge))
}

// NewVolTargetWeightsOperator constructs a volatility-targeted weight SignalOperator.
func NewVolTargetWeightsOperator(src, volOp SignalOperator, cfg VolTargetConfig) (SignalOperator, error) {
	if src == nil || volOp == nil {
		return nil, signal.ErrInvalidConfig
	}
	sc := signal.VolTargetConfig{
		TargetVolBps: fixed.NewSignedBps(int64(cfg.TargetVolBps)), MaxWeightBps: fixed.NewSignedBps(int64(cfg.MaxWeightBps)),
		MaxGrossBps: fixed.NewSignedBps(int64(cfg.MaxGrossBps)), MaxAge: cfg.MaxAge,
	}
	return wrapSigOp(signal.NewVolTargetWeights(src.unwrapOperator(), volOp.unwrapOperator(), sc))
}

// NewRegime4AxisOperator constructs the four-axis regime classification SignalOperator.
func NewRegime4AxisOperator(cfg Regime4AxisConfig) (SignalOperator, error) {
	bps, err := parseBpsList([5]int{cfg.HamiltonP00Bps, cfg.HamiltonP11Bps, cfg.HamiltonInitialSigmaBps, cfg.HamiltonSigmaFloorBps, cfg.HamiltonSigmaCeilingBps})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", signal.ErrInvalidConfig, err)
	}
	fIDs := make([]spec.InstrumentID, len(cfg.FundingIDs))
	for i, id := range cfg.FundingIDs {
		fIDs[i] = toSpecID(id)
	}
	sc := signal.Regime4AxisConfig{
		MinDwellDays: cfg.MinDwellDays, HamiltonBaselineWindow: cfg.HamiltonBaselineWindow,
		RVShortWindow: cfg.RVShortWindow, RVLongWindow: cfg.RVLongWindow, ERShortWindow: cfg.ERShortWindow,
		ERLongWindow: cfg.ERLongWindow, DrawdownWindow: cfg.DrawdownWindow, CorrWindow: cfg.CorrWindow,
		HamiltonP00Bps: bps[0], HamiltonP11Bps: bps[1], HamiltonInitialSigmaBps: bps[2],
		HamiltonSigmaFloorBps: bps[3], HamiltonSigmaCeilingBps: bps[4],
		HamiltonLowSigmaMultBps:  fixed.NewSignedBps(int64(cfg.HamiltonLowSigmaMultBps)),
		HamiltonHighSigmaMultBps: fixed.NewSignedBps(int64(cfg.HamiltonHighSigmaMultBps)),
		InflationCorrBps:         fixed.NewSignedBps(int64(cfg.InflationCorrBps)),
		RiskOffBTCStockBps:       fixed.NewSignedBps(int64(cfg.RiskOffBTCStockBps)),
		CarryRichAPRBps:          fixed.NewSignedBps(int64(cfg.CarryRichAPRBps)),
		CarryNeutralFloorAPRBps:  fixed.NewSignedBps(int64(cfg.CarryNeutralFloorAPRBps)),
		EquityID:                 toSpecID(cfg.EquityID), BondID: toSpecID(cfg.BondID), BTCID: toSpecID(cfg.BTCID),
		FundingIDs: fIDs, FundingPeriodsPerYear: cfg.FundingPeriodsPerYear, VIXSeries: cfg.VIXSeries, VIX3MSeries: cfg.VIX3MSeries,
	}
	return wrapSigOp(signal.NewRegime4Axis(sc))
}

func parseBpsList(vals [5]int) ([5]fixed.Bps, error) {
	var out [5]fixed.Bps
	for i, v := range vals {
		b, err := fixed.NewBps(int64(v))
		if err != nil {
			return out, err
		}
		out[i] = b
	}
	return out, nil
}

// MarketBuy constructs a market buy Intent with venue-default TIF resolution.
func MarketBuy(realm Realm, id InstrumentID, qty string) (Intent, error) {
	return buildMarketIntent(realm, id, "buy", qty)
}

// MarketSell constructs a market sell Intent with venue-default TIF resolution.
func MarketSell(realm Realm, id InstrumentID, qty string) (Intent, error) {
	return buildMarketIntent(realm, id, "sell", qty)
}

func buildMarketIntent(realm Realm, id InstrumentID, side, qty string) (Intent, error) {
	if _, err := toSpecRealm(realm); err != nil {
		return Intent{}, err
	}
	if err := toSpecID(id).Validate(); err != nil {
		return Intent{}, err
	}
	if _, err := parseDec(qty, true); err != nil {
		return Intent{}, err
	}
	return Intent{Action: "submit", Realm: realm, InstrumentID: id, Side: side, OrderType: "market", Qty: qty}, nil
}

// CancelOrder constructs a cancellation Intent for clientOrderID in realm.
func CancelOrder(realm Realm, clientOrderID string) Intent {
	return Intent{Action: "cancel", TargetClientOrderID: clientOrderID, Realm: realm}
}

func validateTargetWeights(weights map[InstrumentID]float64) error {
	var total float64
	for id, w := range weights {
		if err := toSpecID(id).Validate(); err != nil {
			return err
		}
		if math.IsNaN(w) || math.IsInf(w, 0) || w < 0 {
			return fmt.Errorf("parangsae: invalid weight %v for %s", w, toSpecID(id).String())
		}
		total += w
	}
	if total > 1.0+1e-9 {
		return fmt.Errorf("parangsae: weights sum %v exceeds 1.0", total)
	}
	return nil
}

func computeTargetQty(equity, markPx fixed.Int128, weight float64, lotStep fixed.Int128) (fixed.Int128, error) {
	if weight <= 0 || equity.Sign() <= 0 {
		return fixed.Int128{}, nil
	}
	wFixed, err := fixed.ParseQuantize(strconv.FormatFloat(weight, 'g', -1, 64), fixed.Int128{}, fixed.RoundTrunc)
	if err != nil {
		return fixed.Int128{}, err
	}
	notional, err := equity.MulDivFloor(wFixed, fixed.ScaleInt128)
	if err != nil {
		return fixed.Int128{}, err
	}
	rawQty, err := notional.MulDivFloor(fixed.ScaleInt128, markPx)
	if err != nil {
		return fixed.Int128{}, err
	}
	return floorLotStep(rawQty, lotStep), nil
}

func floorLotStep(qty, step fixed.Int128) fixed.Int128 {
	k, err := qty.MulDivFloor(fixed.Int128FromRaw(1), step)
	if qty.Sign() <= 0 || step.Sign() <= 0 || err != nil || k.Sign() <= 0 {
		return fixed.Int128{}
	}
	out, _ := k.MulDivFloor(step, fixed.Int128FromRaw(1))
	return out
}
