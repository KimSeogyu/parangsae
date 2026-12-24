package engine

import (
	"testing"

	"github.com/KimSeogyu/parangsae/instrument"
)

func TestDefaultConfigCapsFillsAtTenPercentOfVolumeInEveryMarket(t *testing.T) {
	for _, market := range []instrument.Market{
		instrument.MarketKRXKOSPI, instrument.MarketKRXKOSDAQ, instrument.MarketKRXETF,
		instrument.MarketUS, instrument.MarketCryptoSpot, instrument.MarketCryptoPerp,
	} {
		cfg := DefaultConfig(market)
		if cfg.LiquidityPolicy != instrument.LiquidityVolumeCap || cfg.MaxParticipationBps.Int64() != 1000 {
			t.Errorf("market %v: liquidity policy %v with a cap of %d bps, want volume_cap at 1000 bps",
				market, cfg.LiquidityPolicy, cfg.MaxParticipationBps.Int64())
		}
	}
}
