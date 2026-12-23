package binance

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/pit"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func venueMarket(v Venue) instrument.Market {
	if v == VenuePerp {
		return instrument.MarketCryptoPerp
	}
	return instrument.MarketCryptoSpot
}

func buildCausalTimestamps(eventMs int64, now time.Time) timeline.Timestamps {
	recvUs := max(now.UTC().UnixMicro(), int64(1))
	eventUs := recvUs
	if eventMs > 0 {
		eventUs = eventMs * 1000
	}
	availUs := max(recvUs, eventUs)
	return timeline.Timestamps{
		Event:     timeline.NewEventTs(timeline.UtcMicros(eventUs)),
		Available: timeline.NewAvailableTs(timeline.UtcMicros(availUs)),
		Received:  timeline.NewReceivedTs(timeline.UtcMicros(recvUs)),
	}
}

func parsePriceQtyPair(pxRaw, qtyRaw string) (fixed.Price, fixed.Qty, error) {
	pxTicks, err := parseBinanceDecimal(pxRaw)
	if err != nil {
		return fixed.Price{}, fixed.Qty{}, fmt.Errorf("%w: price %q: %w", execution.ErrPayloadInvalid, pxRaw, err)
	}
	qtyTicks, err := parseBinanceDecimal(qtyRaw)
	if err != nil {
		return fixed.Price{}, fixed.Qty{}, fmt.Errorf("%w: qty %q: %w", execution.ErrPayloadInvalid, qtyRaw, err)
	}
	px, err := fixed.NewPrice(pxTicks)
	if err != nil {
		return fixed.Price{}, fixed.Qty{}, err
	}
	qty, err := fixed.NewQty(qtyTicks)
	if err != nil {
		return fixed.Price{}, fixed.Qty{}, err
	}
	return px, qty, nil
}

func parseBookLevels(rows [][]string, isSnapshot bool) ([]pit.BookLevel, error) {
	levels := make([]pit.BookLevel, 0, len(rows))
	for _, row := range rows {
		if len(row) < 2 {
			return nil, fmt.Errorf("%w: malformed book level", execution.ErrPayloadInvalid)
		}
		px, qty, err := parsePriceQtyPair(row[0], row[1])
		if err != nil {
			return nil, err
		}
		if px.Ticks() <= 0 {
			return nil, fmt.Errorf("%w: non-positive book level price", execution.ErrPayloadInvalid)
		}
		if isSnapshot && qty.Ticks() <= 0 {
			continue
		}
		levels = append(levels, pit.BookLevel{Price: px, Qty: qty})
	}
	return levels, nil
}

func parseRESTDepthSnapshot(symbol string, market instrument.Market, now time.Time, body []byte) (pit.OrderBookL2, int64, error) {
	var out struct {
		LastUpdateID uint64     `json:"lastUpdateId"`
		EventMs      int64      `json:"E"`
		TradeMs      int64      `json:"T"`
		Bids         [][]string `json:"bids"`
		Asks         [][]string `json:"asks"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return pit.OrderBookL2{}, 0, fmt.Errorf("%w: decode depth snapshot: %w", execution.ErrPayloadInvalid, err)
	}
	bids, err := parseBookLevels(out.Bids, true)
	if err != nil {
		return pit.OrderBookL2{}, 0, err
	}
	asks, err := parseBookLevels(out.Asks, true)
	if err != nil {
		return pit.OrderBookL2{}, 0, err
	}
	eventMs := out.EventMs
	if eventMs <= 0 {
		eventMs = out.TradeMs
	}
	tsUs := timeline.UtcMicros(max(now.UTC().UnixMicro(), int64(1)))
	if eventMs > 0 {
		tsUs = timeline.UtcMicros(eventMs * 1000)
	}
	return pit.OrderBookL2{
		Symbol:      symbol,
		Market:      market,
		IsSnapshot:  true,
		Sequence:    out.LastUpdateID,
		Bids:        bids,
		Asks:        asks,
		TimestampUs: tsUs,
	}, eventMs, nil
}
