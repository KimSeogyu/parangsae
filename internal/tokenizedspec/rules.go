package tokenizedspec

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const microsPerMinute int64 = 60_000_000

type RampStep struct {
	MinutesBeforeClose  int
	MaxLeverageBps      fixed.SignedBps
	MaxGrossNotionalBps fixed.SignedBps
}

type Config struct {
	MaxOracleDivergenceBps fixed.Bps
	PreCloseRampSteps      []RampStep
}

var (
	ErrInvalidConfig         = errors.New("tokenizedspec: invalid config")
	ErrUnderlyingClosed      = errors.New("tokenizedspec: underlying market closed")
	ErrPreCloseRampExceeded  = errors.New("tokenizedspec: pre-close ramp limit exceeded")
	ErrOracleDivergence      = errors.New("tokenizedspec: oracle divergence exceeded")
	ErrQuoteCurrencyMismatch = errors.New("tokenizedspec: quote currency mismatch")
)

type provider struct{ cfg Config }
type riskRule struct{ cfg Config }

func NewProvider(cfg Config) (spec.AssetSpecProvider, error) {
	div := cfg.MaxOracleDivergenceBps.Int64()
	if div < 0 || div > fixed.BpsDenom {
		return nil, fmt.Errorf("%w: max_oracle_divergence_bps %d", ErrInvalidConfig, div)
	}
	for _, s := range cfg.PreCloseRampSteps {
		if s.MinutesBeforeClose < 0 || s.MaxLeverageBps.Int64() < 0 || s.MaxGrossNotionalBps.Int64() < 0 {
			return nil, fmt.Errorf("%w: negative ramp step parameter", ErrInvalidConfig)
		}
	}
	return provider{cfg: Config{MaxOracleDivergenceBps: cfg.MaxOracleDivergenceBps, PreCloseRampSteps: slices.Clone(cfg.PreCloseRampSteps)}}, nil
}

func (provider) MarginRules() map[spec.VenueID]spec.MarginRule { return nil }
func (p provider) PreTradeRiskRules() []spec.PreTradeRiskRule {
	return []spec.PreTradeRiskRule{riskRule(p)}
}
func (p provider) PositionRiskRules() []spec.PositionRiskRule {
	return []spec.PositionRiskRule{riskRule(p)}
}
func (provider) AssetSpecCodeEntries() map[string]string {
	return map[string]string{"internal/tokenizedspec": CodeVersion}
}
func (provider) AssetSpecCodeSHA256() string {
	sum := sha256.Sum256([]byte("internal/tokenizedspec " + CodeVersion + "\n"))
	return hex.EncodeToString(sum[:])
}

func (p provider) ValidateRunConfig(barInterval string, fillDelayBars int) error {
	barDur, err := parseBarDuration(barInterval)
	if err != nil {
		return err
	}
	if fillDelayBars < 0 || int64(fillDelayBars) > math.MaxInt64/int64(barDur)-1 {
		return fmt.Errorf("%w: invalid fill_delay_bars %d", ErrInvalidConfig, fillDelayBars)
	}
	minCloseDur := time.Duration(fillDelayBars+1) * barDur
	for _, step := range p.cfg.PreCloseRampSteps {
		if step.MaxGrossNotionalBps.Int64() != 0 || int64(step.MinutesBeforeClose) > math.MaxInt64/int64(time.Minute) {
			continue
		}
		if time.Duration(step.MinutesBeforeClose)*time.Minute < minCloseDur {
			return fmt.Errorf("%w: zero-gross ramp %dm < %s", ErrInvalidConfig, step.MinutesBeforeClose, minCloseDur)
		}
	}
	return nil
}

func parseBarDuration(barInterval string) (time.Duration, error) {
	durs := map[string]time.Duration{"1m": time.Minute, "5m": 5 * time.Minute, "15m": 15 * time.Minute, "1h": time.Hour, "1d": 24 * time.Hour}
	if d, ok := durs[barInterval]; ok {
		return d, nil
	}
	return 0, fmt.Errorf("%w: unsupported bar_interval %q", ErrInvalidConfig, barInterval)
}

func resolveTokenizedCalendar(inst spec.InstrumentSpec, venue spec.VenueSpec, listing spec.ListingSpec) (spec.Calendar, bool, error) {
	if inst.AssetClass != spec.AssetTokenizedEquity {
		return nil, false, nil
	}
	if listing.QuoteAsset != venue.AccountBaseCurrency {
		return nil, false, fmt.Errorf("%w: listing %s vs account %s", ErrQuoteCurrencyMismatch, listing.QuoteAsset, venue.AccountBaseCurrency)
	}
	cal, err := spec.CalendarByName(listing.UnderlyingReferenceCalendar)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
	}
	return cal, true, nil
}

func isSessionOpen(cal spec.Calendar, d timeline.Date, availUs int64) bool {
	return cal.IsTradingDay(d) && availUs >= cal.SessionOpenMicros(d) && availUs < cal.SessionCloseMicros(d)
}

func scaleSignedBpsFloor(v fixed.Int128, bps int64) (fixed.Int128, error) {
	return v.MulDivFloor(fixed.Int128FromRaw(bps), fixed.Int128FromRaw(fixed.BpsDenom))
}

func notionalCeil(qty, markPrice fixed.Int128) (fixed.Int128, error) {
	absQ, err := qty.Abs()
	if err != nil {
		return fixed.Int128{}, err
	}
	return absQ.MulDivCeil(markPrice, fixed.ScaleInt128)
}

func matchRampLimits(steps []RampStep, remUs int64) (int64, int64, bool) {
	var minLev, minGross int64
	matched := false
	for _, step := range steps {
		if int64(step.MinutesBeforeClose) <= math.MaxInt64/microsPerMinute && remUs > int64(step.MinutesBeforeClose)*microsPerMinute {
			continue
		}
		lev, gross := step.MaxLeverageBps.Int64(), step.MaxGrossNotionalBps.Int64()
		if !matched {
			minLev, minGross, matched = lev, gross, true
			continue
		}
		minLev, minGross = min(minLev, lev), min(minGross, gross)
	}
	return minLev, minGross, matched
}

func (r riskRule) CheckEntry(ctx spec.PreTradeContext) error {
	cal, ok, err := resolveTokenizedCalendar(ctx.Instrument, ctx.Venue, ctx.Listing)
	if err != nil || !ok || ctx.ReduceOnly {
		return err
	}
	if !ctx.Side.Valid() || ctx.OrderQty.Sign() <= 0 {
		return fmt.Errorf("%w: invalid side or non-positive order qty", ErrInvalidConfig)
	}
	d := cal.TradingDateAt(ctx.AvailUs)
	if !isSessionOpen(cal, d, ctx.AvailUs) {
		return fmt.Errorf("%w: %s closed at %d", ErrUnderlyingClosed, cal.Name(), ctx.AvailUs)
	}
	if err := checkPreCloseRampEntry(ctx, r.cfg.PreCloseRampSteps, cal.SessionCloseMicros(d)-ctx.AvailUs); err != nil {
		return err
	}
	return checkOracleDivergence(ctx, r.cfg.MaxOracleDivergenceBps)
}

func wrapRampErr(err error) error { return fmt.Errorf("%w: %w", ErrPreCloseRampExceeded, err) }

func checkPreCloseRampEntry(ctx spec.PreTradeContext, steps []RampStep, remUs int64) error {
	maxLevBps, maxGrossBps, active := matchRampLimits(steps, remUs)
	if !active {
		return nil
	}
	if ctx.MarkPrice.Sign() <= 0 || ctx.AccountEquity.Sign() <= 0 {
		return fmt.Errorf("%w: non-positive mark price or account equity", ErrPreCloseRampExceeded)
	}
	signedQty := ctx.OrderQty
	if ctx.Side == spec.SideSell {
		var err error
		if signedQty, err = signedQty.Neg(); err != nil {
			return wrapRampErr(err)
		}
	}
	postQty, err := ctx.CurrentPositionQty.Add(signedQty)
	if err != nil {
		return wrapRampErr(err)
	}
	postNotional, err := notionalCeil(postQty, ctx.MarkPrice)
	if err != nil {
		return wrapRampErr(err)
	}
	return checkRampCaps(ctx, postNotional, maxLevBps, maxGrossBps)
}

func checkRampCaps(ctx spec.PreTradeContext, postNotional fixed.Int128, maxLevBps, maxGrossBps int64) error {
	levCap, err := scaleSignedBpsFloor(ctx.AccountEquity, maxLevBps)
	if err != nil {
		return wrapRampErr(err)
	}
	if postNotional.Cmp(levCap) > 0 {
		return fmt.Errorf("%w: post notional %s > lev cap %s", ErrPreCloseRampExceeded, postNotional, levCap)
	}
	grossCap, err := scaleSignedBpsFloor(ctx.AccountEquity, maxGrossBps)
	if err != nil {
		return wrapRampErr(err)
	}
	totalGross, err := ctx.OtherPositionsGrossNotional.Add(postNotional)
	if err != nil {
		return wrapRampErr(err)
	}
	if totalGross.Cmp(grossCap) > 0 {
		return fmt.Errorf("%w: gross notional %s > gross cap %s", ErrPreCloseRampExceeded, totalGross, grossCap)
	}
	return nil
}

func checkOracleDivergence(ctx spec.PreTradeContext, maxDivBps fixed.Bps) error {
	if ctx.MarkPrice.Sign() <= 0 || ctx.UnderlyingRefClose.Sign() <= 0 {
		return fmt.Errorf("%w: non-positive mark or underlying ref close", ErrOracleDivergence)
	}
	diff := new(big.Int).Abs(new(big.Int).Sub(ctx.MarkPrice.BigInt(), ctx.UnderlyingRefClose.BigInt()))
	lhs := new(big.Int).Mul(diff, big.NewInt(fixed.BpsDenom))
	rhs := new(big.Int).Mul(ctx.UnderlyingRefClose.BigInt(), big.NewInt(maxDivBps.Int64()))
	if lhs.Cmp(rhs) > 0 {
		return fmt.Errorf("%w: mark %s vs ref %s", ErrOracleDivergence, ctx.MarkPrice, ctx.UnderlyingRefClose)
	}
	return nil
}

func finalRampStep(steps []RampStep) (RampStep, bool) {
	if len(steps) == 0 {
		return RampStep{}, false
	}
	best := steps[0]
	for _, s := range steps[1:] {
		aLev, bLev := s.MaxLeverageBps.Int64(), best.MaxLeverageBps.Int64()
		if s.MinutesBeforeClose < best.MinutesBeforeClose ||
			(s.MinutesBeforeClose == best.MinutesBeforeClose && (aLev < bLev || (aLev == bLev && s.MaxGrossNotionalBps.Int64() < best.MaxGrossNotionalBps.Int64()))) {
			best = s
		}
	}
	return best, true
}

func zeroQtyPtr() (*fixed.Int128, error) {
	var zero fixed.Int128
	return &zero, nil
}

func (r riskRule) MaxPositionAbsQty(ctx spec.PositionRiskContext) (*fixed.Int128, error) {
	cal, ok, err := resolveTokenizedCalendar(ctx.Instrument, ctx.Venue, ctx.Listing)
	if err != nil || !ok {
		return nil, err
	}
	if ctx.AccountEquity.Sign() <= 0 {
		return zeroQtyPtr()
	}
	d := cal.TradingDateAt(ctx.AvailUs)
	if !isSessionOpen(cal, d, ctx.AvailUs) {
		if final, has := finalRampStep(r.cfg.PreCloseRampSteps); has && final.MaxGrossNotionalBps.Int64() == 0 {
			return zeroQtyPtr()
		}
		return nil, nil
	}
	maxLevBps, maxGrossBps, active := matchRampLimits(r.cfg.PreCloseRampSteps, cal.SessionCloseMicros(d)-ctx.AvailUs)
	if !active {
		return nil, nil
	}
	if maxLevBps == 0 || maxGrossBps == 0 {
		return zeroQtyPtr()
	}
	return computeRampMaxAbsQty(ctx, maxLevBps, maxGrossBps)
}

func computeRampMaxAbsQty(ctx spec.PositionRiskContext, maxLevBps, maxGrossBps int64) (*fixed.Int128, error) {
	if ctx.MarkPrice.Sign() <= 0 || ctx.Listing.LotStep.Sign() <= 0 {
		return nil, fmt.Errorf("%w: non-positive mark price or lot step", ErrInvalidConfig)
	}
	levCapNotional, err := scaleSignedBpsFloor(ctx.AccountEquity, maxLevBps)
	if err != nil {
		return nil, err
	}
	levCapQty, err := levCapNotional.MulDivFloor(fixed.ScaleInt128, ctx.MarkPrice)
	if err != nil {
		return nil, err
	}
	rawMax, err := applyGrossPortfolioCap(ctx, levCapQty, maxGrossBps)
	if err != nil {
		return nil, err
	}
	steps, err := rawMax.MulDivFloor(fixed.Int128FromRaw(1), ctx.Listing.LotStep)
	if err != nil {
		return nil, err
	}
	q, err := steps.MulDivTrunc(ctx.Listing.LotStep, fixed.Int128FromRaw(1))
	if err != nil {
		return nil, err
	}
	return &q, nil
}

func applyGrossPortfolioCap(ctx spec.PositionRiskContext, levCapQty fixed.Int128, maxGrossBps int64) (fixed.Int128, error) {
	grossCap, err := scaleSignedBpsFloor(ctx.AccountEquity, maxGrossBps)
	if err != nil {
		return fixed.Int128{}, err
	}
	curNotional, err := notionalCeil(ctx.CurrentPositionQty, ctx.MarkPrice)
	if err != nil {
		return fixed.Int128{}, err
	}
	portfolioGross, err := ctx.OtherPositionsGrossNotional.Add(curNotional)
	if err != nil {
		return fixed.Int128{}, err
	}
	if portfolioGross.Cmp(grossCap) <= 0 {
		return levCapQty, nil
	}
	curAbs, err := ctx.CurrentPositionQty.Abs()
	if err != nil {
		return fixed.Int128{}, err
	}
	grossCapQty, err := curAbs.MulDivFloor(grossCap, portfolioGross)
	if err != nil || grossCapQty.Cmp(levCapQty) >= 0 {
		return levCapQty, err
	}
	return grossCapQty, nil
}
