package instrument

import (
	"errors"
	"fmt"
	"strings"
)

type LiquidityPolicy uint8

const (
	LiquidityVolumeCap LiquidityPolicy = 0
	LiquidityETFLP     LiquidityPolicy = 1
)

var ErrInvalidLiquidityPolicy = errors.New("instrument: invalid liquidity policy")

func DefaultLiquidityPolicy(m Market) LiquidityPolicy {
	switch m {
	case MarketKRXETF:
		return LiquidityETFLP
	case MarketKRXKOSPI, MarketKRXKOSDAQ, MarketUS, MarketCryptoSpot, MarketCryptoPerp:
		return LiquidityVolumeCap
	default:
		return LiquidityVolumeCap
	}
}

func FormatLiquidityPolicy(p LiquidityPolicy) string {
	switch p {
	case LiquidityVolumeCap:
		return ""
	case LiquidityETFLP:
		return "etf_lp"
	default:
		return fmt.Sprintf("liquidity_policy_%d", p)
	}
}

func ParseLiquidityPolicy(raw string) (LiquidityPolicy, error) {
	switch strings.TrimSpace(raw) {
	case "", "volume_cap":
		return LiquidityVolumeCap, nil
	case "etf_lp":
		return LiquidityETFLP, nil
	default:
		return LiquidityVolumeCap, fmt.Errorf("%w: %q", ErrInvalidLiquidityPolicy, raw)
	}
}

func (p LiquidityPolicy) Validate() error {
	if p != LiquidityVolumeCap && p != LiquidityETFLP {
		return fmt.Errorf("%w: %d", ErrInvalidLiquidityPolicy, p)
	}
	return nil
}
