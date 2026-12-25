package ledger

import (
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func selectMarkPriceAndTs(mq MarkQuote, mkt spec.MarketType, posSign int) (fixed.Int128, int64) {
	if mkt != spec.MarketPerp {
		if px, ts, ok := selectNonPerpQuote(mq, posSign); ok {
			return px, ts
		}
	}
	if mq.Price.Sign() > 0 {
		return mq.Price, mq.TsUtcUs
	}
	return mq.IndexPrice, mq.TsUtcUs
}

func selectNonPerpQuote(mq MarkQuote, posSign int) (fixed.Int128, int64, bool) {
	if posSign > 0 && mq.BidPrice.Sign() > 0 {
		return mq.BidPrice, quoteTsOrDefault(mq.BidTsUtcUs, mq.TsUtcUs), true
	}
	if posSign < 0 && mq.AskPrice.Sign() > 0 {
		return mq.AskPrice, quoteTsOrDefault(mq.AskTsUtcUs, mq.TsUtcUs), true
	}
	if posSign == 0 && mq.BidPrice.Sign() > 0 && mq.AskPrice.Sign() > 0 {
		if sum, err := mq.BidPrice.Add(mq.AskPrice); err == nil {
			mid, _ := sum.MulDivFloor(fixed.Int128FromRaw(1), fixed.Int128FromRaw(2))
			return mid, midQuoteTs(mq), true
		}
	}
	return fixed.Int128{}, 0, false
}

func quoteTsOrDefault(specific, fallback int64) int64 {
	if specific != 0 {
		return specific
	}
	return fallback
}

func midQuoteTs(mq MarkQuote) int64 {
	if mq.BidTsUtcUs != 0 && mq.AskTsUtcUs != 0 {
		return min(mq.BidTsUtcUs, mq.AskTsUtcUs)
	}
	return mq.TsUtcUs
}

func minInt128(a, b fixed.Int128) fixed.Int128 {
	if a.Cmp(b) < 0 {
		return a
	}
	return b
}

func maxInt128(a, b fixed.Int128) fixed.Int128 {
	if a.Cmp(b) > 0 {
		return a
	}
	return b
}

func mustNeg(v fixed.Int128) fixed.Int128 {
	n, _ := v.Neg()
	return n
}

func mustSub(a, b fixed.Int128) fixed.Int128 {
	d, _ := a.Sub(b)
	return d
}
