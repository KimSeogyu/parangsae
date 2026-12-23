package engine

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/fixed"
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

func validateSleeveSpec(s SleeveSpec, seen map[string]bool) error {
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
	return nil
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
		if err := validateSleeveSpec(s, seen); err != nil {
			return err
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
