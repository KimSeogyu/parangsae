package instrument

import "github.com/KimSeogyu/parangsae/internal/timeline"

func DailyBarCloseMicros(date timeline.Date, m Market) timeline.UtcMicros {
	switch m {
	case MarketUS:
		return date.USMarketCloseMicros()
	case MarketCryptoSpot, MarketCryptoPerp:
		return timeline.UtcMicros(date.AddDays(1).TimeUTC().UnixMicro() - 1)
	default:
		return date.KSTMarketCloseMicros()
	}
}

func DateAt(us timeline.UtcMicros, m Market) timeline.Date {
	switch m {
	case MarketUS:
		return timeline.DateFromNYMicros(us)
	case MarketCryptoSpot, MarketCryptoPerp:
		return timeline.DateFromUTCMicros(us)
	default:
		return timeline.DateFromKSTMicros(us)
	}
}
