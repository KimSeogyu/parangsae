package engine

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"parangsae/internal/execution"
	"parangsae/internal/fixed"
	"parangsae/internal/instrument"
	"parangsae/internal/ledger"
)

var (
	ErrInvalidAllocatorConfig = errors.New("engine: invalid allocator configuration")
)

type SleeveSpec struct {
	Name      string
	Factory   func() Strategy
	WeightBps fixed.Bps
}

type AllocatorConfig struct {
	Name           string
	Sleeves        []SleeveSpec
	MaxDrawdownBps fixed.Bps
}

type allocatorSleeve struct {
	name      string
	strategy  Strategy
	weightBps fixed.Bps
}

type MultiStrategyAllocator struct {
	name           string
	sleeves        []allocatorSleeve
	maxDrawdownBps fixed.Bps
	peakEquity     int64
	halted         bool
}

func validateAllocatorConfig(cfg AllocatorConfig) error {
	if len(cfg.Sleeves) == 0 {
		return fmt.Errorf("%w: empty sleeves", ErrInvalidAllocatorConfig)
	}
	if cfg.MaxDrawdownBps.Int64() < 0 || cfg.MaxDrawdownBps.Int64() > fixed.BpsDenom {
		return fmt.Errorf("%w: max_drawdown_bps %d out of [0, 10000]", ErrInvalidAllocatorConfig, cfg.MaxDrawdownBps.Int64())
	}
	seen := make(map[string]bool, len(cfg.Sleeves))
	var weightSum int64
	for _, s := range cfg.Sleeves {
		if s.Name == "" || strings.Contains(s.Name, ":") || strings.TrimSpace(s.Name) != s.Name {
			return fmt.Errorf("%w: invalid sleeve name %q", ErrInvalidAllocatorConfig, s.Name)
		}
		if seen[s.Name] {
			return fmt.Errorf("%w: duplicate sleeve name %q", ErrInvalidAllocatorConfig, s.Name)
		}
		seen[s.Name] = true
		if s.Factory == nil {
			return fmt.Errorf("%w: nil factory for sleeve %q", ErrInvalidAllocatorConfig, s.Name)
		}
		if s.WeightBps.Int64() <= 0 || s.WeightBps.Int64() > fixed.BpsDenom {
			return fmt.Errorf("%w: invalid weight_bps %d for sleeve %q", ErrInvalidAllocatorConfig, s.WeightBps.Int64(), s.Name)
		}
		var err error
		weightSum, err = fixed.CheckedAdd(weightSum, s.WeightBps.Int64())
		if err != nil || weightSum > fixed.BpsDenom {
			return fmt.Errorf("%w: sleeve weights sum exceeds 10000 bps", ErrInvalidAllocatorConfig)
		}
	}
	return nil
}

func NewMultiStrategyAllocator(cfg AllocatorConfig) (*MultiStrategyAllocator, error) {
	if err := validateAllocatorConfig(cfg); err != nil {
		return nil, err
	}
	name := cfg.Name
	if name == "" {
		name = "multi_strategy_allocator"
	}
	specs := make([]SleeveSpec, len(cfg.Sleeves))
	copy(specs, cfg.Sleeves)
	sort.Slice(specs, func(i, j int) bool {
		return specs[i].Name < specs[j].Name
	})
	sleeves := make([]allocatorSleeve, 0, len(specs))
	for _, spec := range specs {
		st := spec.Factory()
		if st == nil {
			return nil, fmt.Errorf("%w: factory returned nil strategy for sleeve %q", ErrInvalidAllocatorConfig, spec.Name)
		}
		sleeves = append(sleeves, allocatorSleeve{
			name:      spec.Name,
			strategy:  st,
			weightBps: spec.WeightBps,
		})
	}
	return &MultiStrategyAllocator{
		name:           name,
		sleeves:        sleeves,
		maxDrawdownBps: cfg.MaxDrawdownBps,
	}, nil
}

func AllocatorFactory(cfg AllocatorConfig) (func() Strategy, error) {
	if err := validateAllocatorConfig(cfg); err != nil {
		return nil, err
	}
	copied := make([]SleeveSpec, len(cfg.Sleeves))
	copy(copied, cfg.Sleeves)
	cfgCopy := AllocatorConfig{
		Name:           cfg.Name,
		Sleeves:        copied,
		MaxDrawdownBps: cfg.MaxDrawdownBps,
	}
	return func() Strategy {
		a, err := NewMultiStrategyAllocator(cfgCopy)
		if err != nil {
			panic(err)
		}
		return a
	}, nil
}

func (a *MultiStrategyAllocator) Name() string { return a.name }

func (a *MultiStrategyAllocator) Halted() bool { return a.halted }

func referencePriceForOrder(ctx *CausalContext, ord execution.OrderRequest) fixed.Price {
	var best int64
	if m, ok := ctx.Mark(ord.Symbol); ok && m.Ticks() > best {
		best = m.Ticks()
	}
	if ord.ExpectedPrice.Ticks() > best {
		best = ord.ExpectedPrice.Ticks()
	}
	if ord.LimitPrice.Ticks() > best {
		best = ord.LimitPrice.Ticks()
	}
	if ord.StopPrice.Ticks() > best {
		best = ord.StopPrice.Ticks()
	}
	if best <= 0 {
		return fixed.Price{}
	}
	px, err := fixed.NewPrice(best)
	if err != nil {
		return fixed.Price{}
	}
	return px
}

func capOpeningOrderQty(ctx *CausalContext, ord execution.OrderRequest, budgetTicks int64) (fixed.Qty, int64, bool) {
	if budgetTicks <= 0 || ord.Qty.Ticks() <= 0 {
		return fixed.Qty{}, 0, false
	}
	refPx := referencePriceForOrder(ctx, ord)
	if refPx.Ticks() <= 0 {
		return fixed.Qty{}, 0, false
	}
	est, err := fixed.CalcNotionalCeil(refPx, ord.Qty)
	if err != nil || est.Ticks() <= 0 {
		return fixed.Qty{}, 0, false
	}
	if est.Ticks() <= budgetTicks {
		return ord.Qty, est.Ticks(), true
	}
	capTicks, err := fixed.MulDivFloor(budgetTicks, fixed.Scale, refPx.Ticks())
	if err != nil {
		return fixed.Qty{}, 0, false
	}
	effMarket := ord.Market
	if effMarket == 0 {
		if bar, ok := ctx.LatestBar(ord.Symbol); ok {
			effMarket = bar.Market
		}
	}
	if instrument.IsKRXExchangeMarket(effMarket) {
		capTicks = (capTicks / fixed.Scale) * fixed.Scale
	}
	if capTicks <= 0 {
		return fixed.Qty{}, 0, false
	}
	q, err := fixed.NewQty(capTicks)
	if err != nil {
		return fixed.Qty{}, 0, false
	}
	cappedNotional, err := fixed.CalcNotionalCeil(refPx, q)
	if err != nil || cappedNotional.Ticks() <= 0 {
		return fixed.Qty{}, 0, false
	}
	if cappedNotional.Ticks() > budgetTicks {
		if instrument.IsKRXExchangeMarket(effMarket) {
			return fixed.Qty{}, 0, false
		}
		capTicks--
		if capTicks <= 0 {
			return fixed.Qty{}, 0, false
		}
		q, err = fixed.NewQty(capTicks)
		if err != nil {
			return fixed.Qty{}, 0, false
		}
		cappedNotional, err = fixed.CalcNotionalCeil(refPx, q)
		if err != nil || cappedNotional.Ticks() <= 0 || cappedNotional.Ticks() > budgetTicks {
			return fixed.Qty{}, 0, false
		}
	}
	return q, cappedNotional.Ticks(), true
}

func (a *MultiStrategyAllocator) OnDecision(ctx *CausalContext) ([]execution.OrderRequest, error) {
	eqCash, err := ctx.Equity()
	if err != nil {
		return nil, err
	}
	eq := eqCash.Ticks()
	if eq > a.peakEquity {
		a.peakEquity = eq
	}
	if !a.halted && a.maxDrawdownBps.Int64() > 0 && a.peakEquity > 0 && eq < a.peakEquity {
		ddTicks, subErr := fixed.CheckedSub(a.peakEquity, eq)
		if subErr != nil {
			return nil, subErr
		}
		ddBps, mulErr := fixed.MulDivFloor(ddTicks, fixed.BpsDenom, a.peakEquity)
		if mulErr != nil {
			return nil, mulErr
		}
		if ddBps >= a.maxDrawdownBps.Int64() {
			a.halted = true
		}
	}

	remLong := make(map[string]int64)
	remShort := make(map[string]int64)
	getRemLong := func(sym string) int64 {
		if v, ok := remLong[sym]; ok {
			return v
		}
		v := ctx.PositionQty(sym).Ticks()
		remLong[sym] = v
		return v
	}
	getRemShort := func(sym string) int64 {
		if v, ok := remShort[sym]; ok {
			return v
		}
		v := ctx.ShortPositionQty(sym).Ticks()
		remShort[sym] = v
		return v
	}

	claimedOpenSym := make(map[string]string)
	var out []execution.OrderRequest
	for _, sl := range a.sleeves {
		rawOrders, err := sl.strategy.OnDecision(ctx)
		if err != nil {
			return nil, fmt.Errorf("sleeve %s: %w", sl.name, err)
		}
		if len(rawOrders) == 0 {
			continue
		}
		ords := make([]execution.OrderRequest, len(rawOrders))
		copy(ords, rawOrders)
		sort.SliceStable(ords, func(i, j int) bool {
			return CompareOrderRequests(ords[i], ords[j]) < 0
		})
		budgetTicks := int64(0)
		if eq > 0 {
			b, bErr := fixed.MulDivFloor(eq, sl.weightBps.Int64(), fixed.BpsDenom)
			if bErr != nil {
				return nil, bErr
			}
			budgetTicks = b
		}
		for _, ord := range ords {
			if ord.Qty.Ticks() <= 0 {
				continue
			}
			if ord.ReduceOnly {
				var avail int64
				if ord.Side == ledger.SideSell {
					if ord.LocateID != "" {
						continue
					}
					avail = getRemLong(ord.Symbol)
				} else if ord.Side == ledger.SideBuy {
					avail = getRemShort(ord.Symbol)
				} else {
					continue
				}
				if avail <= 0 {
					continue
				}
				if ord.Qty.Ticks() > avail {
					q, qErr := fixed.NewQty(avail)
					if qErr != nil || q.Ticks() <= 0 {
						continue
					}
					ord.Qty = q
				}
				if ord.Side == ledger.SideSell {
					remLong[ord.Symbol] = avail - ord.Qty.Ticks()
				} else {
					remShort[ord.Symbol] = avail - ord.Qty.Ticks()
				}
				ord.ClientOrderID = sl.name + ":" + ord.ClientOrderID
				out = append(out, ord)
				continue
			}

			var availClose int64
			if ord.Side == ledger.SideSell && ord.LocateID == "" {
				availClose = getRemLong(ord.Symbol)
			} else if ord.Side == ledger.SideBuy {
				availClose = getRemShort(ord.Symbol)
			}

			closing := availClose > 0 && ord.Qty.Ticks() <= availClose
			if !closing {
				if a.halted {
					continue
				}
				if prev, taken := claimedOpenSym[ord.Symbol]; taken && prev != sl.name {
					continue
				}
				cappedQty, usedTicks, ok := capOpeningOrderQty(ctx, ord, budgetTicks)
				if !ok {
					continue
				}
				ord.Qty = cappedQty
				budgetTicks -= usedTicks
				claimedOpenSym[ord.Symbol] = sl.name
			}
			if ord.Side == ledger.SideSell {
				avail := getRemLong(ord.Symbol)
				remLong[ord.Symbol] = max(int64(0), avail-ord.Qty.Ticks())
			} else if ord.Side == ledger.SideBuy {
				avail := getRemShort(ord.Symbol)
				remShort[ord.Symbol] = max(int64(0), avail-ord.Qty.Ticks())
			}
			ord.ClientOrderID = sl.name + ":" + ord.ClientOrderID
			out = append(out, ord)
		}
	}
	return out, nil
}
