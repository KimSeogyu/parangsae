package engine

import (
	"slices"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/pit"
)

func sideOrderRank(s ledger.Side) int {
	switch s {
	case ledger.SideSell:
		return 0
	case ledger.SideBuy:
		return 1
	default:
		return 2 + int(s)
	}
}

func cmpInt64(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func cmpStr(a, b string) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func firstNonZero(vals ...int) int {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}

func CompareOrderRequests(a, b execution.OrderRequest) int {
	return firstNonZero(
		cmpInt64(int64(sideOrderRank(a.Side)), int64(sideOrderRank(b.Side))),
		cmpStr(a.Symbol, b.Symbol),
		cmpStr(a.ClientOrderID, b.ClientOrderID),
		cmpInt64(int64(a.Type), int64(b.Type)),
		cmpInt64(a.LimitPrice.Ticks(), b.LimitPrice.Ticks()),
		cmpInt64(a.StopPrice.Ticks(), b.StopPrice.Ticks()),
		cmpInt64(a.Qty.Ticks(), b.Qty.Ticks()),
		cmpInt64(int64(a.TIF), int64(b.TIF)),
		cmpStr(a.LocateID, b.LocateID),
	)
}

func sortOrdersCanonical(orders []execution.OrderRequest) []execution.OrderRequest {
	canonical := slices.Clone(orders)
	slices.SortStableFunc(canonical, CompareOrderRequests)
	return canonical
}

type orderValidationCtx struct {
	seenIDs      map[string]bool
	delistedSyms map[string]bool
	latestBars   map[string]pit.MarketBar
	books        *bookState
	allowShort   bool
}

func validateOrderHeader(ord execution.OrderRequest, vc orderValidationCtx) string {
	if ord.ClientOrderID == "" {
		return "empty_client_order_id"
	}
	if vc.seenIDs[ord.ClientOrderID] {
		return "duplicate_client_order_id"
	}
	vc.seenIDs[ord.ClientOrderID] = true
	if ord.Symbol == "" {
		return "empty_symbol"
	}
	if vc.delistedSyms[ord.Symbol] {
		return "delisted"
	}
	if ord.Side != ledger.SideBuy && ord.Side != ledger.SideSell {
		return "invalid_side"
	}
	if ord.Qty.Ticks() <= 0 {
		return "zero_qty"
	}
	return ""
}

func isValidOrderTIF(tif execution.TimeInForce) bool {
	return tif == 0 || tif == execution.TIFDay || tif == execution.TIFGTC ||
		tif == execution.TIFMOO || tif == execution.TIFMOC ||
		tif == execution.TIFIOC || tif == execution.TIFFOK
}

func validateOrderTypeAndPrices(ord execution.OrderRequest) string {
	isAuctionTIF := ord.TIF == execution.TIFMOO || ord.TIF == execution.TIFMOC
	switch ord.Type {
	case execution.OrderMarket:
		if !ord.LimitPrice.IsZero() {
			return "market_order_with_limit_price"
		}
		if !ord.StopPrice.IsZero() {
			return "unexpected_stop_price"
		}
	case execution.OrderLimit:
		return validateLimitPrices(ord, isAuctionTIF)
	case execution.OrderStop:
		return validateStopPrices(ord, isAuctionTIF)
	case execution.OrderStopLimit:
		return validateStopLimitPrices(ord, isAuctionTIF)
	default:
		return "invalid_order_type"
	}
	return ""
}

func validateLimitPrices(ord execution.OrderRequest, isAuctionTIF bool) string {
	if isAuctionTIF {
		return "auction_tif_requires_market"
	}
	if ord.LimitPrice.Ticks() <= 0 {
		return "zero_limit_price"
	}
	if !ord.StopPrice.IsZero() {
		return "unexpected_stop_price"
	}
	return ""
}

func validateStopPrices(ord execution.OrderRequest, isAuctionTIF bool) string {
	if isAuctionTIF {
		return "auction_tif_requires_market"
	}
	if ord.StopPrice.Ticks() <= 0 {
		return "zero_stop_price"
	}
	if !ord.LimitPrice.IsZero() {
		return "unexpected_limit_price"
	}
	return ""
}

func validateStopLimitPrices(ord execution.OrderRequest, isAuctionTIF bool) string {
	if isAuctionTIF {
		return "auction_tif_requires_market"
	}
	if ord.StopPrice.Ticks() <= 0 {
		return "zero_stop_price"
	}
	if ord.LimitPrice.Ticks() <= 0 {
		return "zero_limit_price"
	}
	return ""
}

func validateOrderSubmission(ord execution.OrderRequest, vc orderValidationCtx) string {
	if reason := validateOrderHeader(ord, vc); reason != "" {
		return reason
	}
	effMarket := ord.Market
	if effMarket == 0 {
		if b, ok := vc.latestBars[ord.Symbol]; ok {
			effMarket = b.Market
		} else {
			effMarket = vc.books.marketOf(ord.Symbol)
		}
	}
	if isKRXMarket(effMarket) && ord.Qty.Ticks()%fixed.Scale != 0 {
		return "fractional_krx_qty"
	}
	if !isValidOrderTIF(ord.TIF) {
		return "invalid_tif"
	}
	if reason := validateOrderTypeAndPrices(ord); reason != "" {
		return reason
	}
	if ord.ReduceOnly && ord.Side != ledger.SideSell && !vc.allowShort {
		return "reduce_only_buy_forbidden"
	}
	return ""
}
