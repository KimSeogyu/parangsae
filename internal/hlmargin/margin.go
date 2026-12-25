package hlmargin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

var ErrInvalidMarginInput = errors.New("hlmargin: invalid margin context")

type provider struct{}

type marginRule struct{}

type marginSelection struct {
	mode     spec.MarginMode
	notional fixed.Int128
	tier     spec.MarginTier
	imDed    fixed.Int128
}

func NewProvider() spec.AssetSpecProvider {
	return provider{}
}

func (provider) MarginRules() map[spec.VenueID]spec.MarginRule {
	return map[spec.VenueID]spec.MarginRule{
		spec.VenueIDHyperliquid: marginRule{},
	}
}

func (provider) PreTradeRiskRules() []spec.PreTradeRiskRule { return nil }

func (provider) PositionRiskRules() []spec.PositionRiskRule { return nil }

func (provider) ValidateRunConfig(_ string, _ int) error { return nil }

func (provider) AssetSpecCodeEntries() map[string]string {
	return map[string]string{"internal/hlmargin": CodeVersion}
}

func (provider) AssetSpecCodeSHA256() string {
	sum := sha256.Sum256([]byte("internal/hlmargin " + CodeVersion + "\n"))
	return hex.EncodeToString(sum[:])
}

func (marginRule) InitialMargin(ctx spec.MarginContext) (fixed.Int128, error) {
	sel, active, err := resolveMarginSelection(ctx)
	if err != nil || !active {
		return fixed.Int128{}, err
	}
	if sel.mode == spec.MarginCross {
		if sel.tier.MaxLeverage.Sign() <= 0 {
			return fixed.Int128{}, fmt.Errorf("%w: non-positive max_leverage", ErrInvalidMarginInput)
		}
		return sel.notional.MulDivCeil(fixed.ScaleInt128, sel.tier.MaxLeverage)
	}
	rawIM, err := sel.notional.FeeCeil(sel.tier.IMRBps)
	if err != nil {
		return fixed.Int128{}, err
	}
	return subClampZero(rawIM, sel.imDed)
}

func (marginRule) MaintenanceMargin(ctx spec.MarginContext) (fixed.Int128, error) {
	sel, active, err := resolveMarginSelection(ctx)
	if err != nil || !active {
		return fixed.Int128{}, err
	}
	if sel.mode == spec.MarginCross {
		if sel.tier.MaxLeverage.Sign() <= 0 {
			return fixed.Int128{}, fmt.Errorf("%w: non-positive max_leverage", ErrInvalidMarginInput)
		}
		im, err := sel.notional.MulDivCeil(fixed.ScaleInt128, sel.tier.MaxLeverage)
		if err != nil {
			return fixed.Int128{}, err
		}
		return im.MulDivCeil(fixed.Int128FromRaw(1), fixed.Int128FromRaw(2))
	}
	rawMM, err := sel.notional.FeeCeil(sel.tier.MMRBps)
	if err != nil {
		return fixed.Int128{}, err
	}
	return subClampZero(rawMM, sel.tier.MaintenanceAmount)
}

func resolveMarginSelection(ctx spec.MarginContext) (marginSelection, bool, error) {
	postQty, err := ctx.PositionQty.Add(ctx.OrderDeltaQty)
	if err != nil {
		return marginSelection{}, false, fmt.Errorf("%w: position overflow: %w", ErrInvalidMarginInput, err)
	}
	if postQty.IsZero() {
		return marginSelection{}, false, nil
	}
	mode := ctx.MarginMode
	if mode == "" {
		mode = ctx.Listing.MarginMode
	}
	if mode != spec.MarginCross && mode != spec.MarginIsolated {
		return marginSelection{}, false, fmt.Errorf("%w: unsupported margin mode %q", ErrInvalidMarginInput, mode)
	}
	if ctx.MarkPrice.Sign() <= 0 {
		return marginSelection{}, false, fmt.Errorf("%w: non-positive mark price", ErrInvalidMarginInput)
	}
	if len(ctx.Listing.MarginTiers) == 0 {
		return marginSelection{}, false, fmt.Errorf("%w: empty margin tiers", ErrInvalidMarginInput)
	}
	absQty, err := postQty.Abs()
	if err != nil {
		return marginSelection{}, false, fmt.Errorf("%w: abs qty overflow: %w", ErrInvalidMarginInput, err)
	}
	notional, err := absQty.MulDivCeil(ctx.MarkPrice, fixed.ScaleInt128)
	if err != nil {
		return marginSelection{}, false, fmt.Errorf("%w: notional overflow: %w", ErrInvalidMarginInput, err)
	}
	tier, imDed, err := selectTier(ctx.Listing.MarginTiers, notional)
	if err != nil {
		return marginSelection{}, false, err
	}
	return marginSelection{mode: mode, notional: notional, tier: tier, imDed: imDed}, true, nil
}

func selectTier(tiers []spec.MarginTier, notional fixed.Int128) (spec.MarginTier, fixed.Int128, error) {
	imDed := tiers[0].IMDeduction
	for i, tier := range tiers {
		var err error
		imDed, err = stepDeduction(tiers, i, imDed)
		if err != nil {
			return spec.MarginTier{}, fixed.Int128{}, err
		}
		if notional.Cmp(tier.MaxNotional) <= 0 || i == len(tiers)-1 {
			return tier, imDed, nil
		}
	}
	return tiers[len(tiers)-1], imDed, nil
}

func stepDeduction(tiers []spec.MarginTier, i int, prev fixed.Int128) (fixed.Int128, error) {
	if i == 0 {
		return prev, nil
	}
	tier := tiers[i]
	if !tier.IMDeduction.IsZero() {
		return tier.IMDeduction, nil
	}
	deltaBps := tier.IMRBps.Int64() - tiers[i-1].IMRBps.Int64()
	if deltaBps == 0 {
		return prev, nil
	}
	step, err := tiers[i-1].MaxNotional.MulDivFloor(fixed.Int128FromRaw(deltaBps), fixed.Int128FromRaw(fixed.BpsDenom))
	if err != nil {
		return fixed.Int128{}, err
	}
	return prev.Add(step)
}

func subClampZero(a, b fixed.Int128) (fixed.Int128, error) {
	diff, err := a.Sub(b)
	if err != nil {
		return fixed.Int128{}, err
	}
	if diff.Sign() < 0 {
		return fixed.Int128{}, nil
	}
	return diff, nil
}
