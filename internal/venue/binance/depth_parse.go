package binance

import (
	"encoding/json"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/timeline"
)

type wireDepthSnapshot struct {
	LastUpdateID uint64     `json:"lastUpdateId"`
	Bids         [][]string `json:"bids"`
	Asks         [][]string `json:"asks"`
}

type wireDepthUpdate struct {
	EventType string     `json:"e"`
	EventTime int64      `json:"E"`
	Symbol    string     `json:"s"`
	FirstU    uint64     `json:"U"`
	FinalU    uint64     `json:"u"`
	PrevU     uint64     `json:"pu"`
	Bids      [][]string `json:"b"`
	Asks      [][]string `json:"a"`
}

func parseDepthSnapshot(body []byte) (uint64, timeline.BookL2Payload, error) {
	var raw wireDepthSnapshot
	if err := json.Unmarshal(body, &raw); err != nil {
		return 0, timeline.BookL2Payload{}, err
	}
	bids, err := parseBookLevels(raw.Bids)
	if err != nil {
		return 0, timeline.BookL2Payload{}, err
	}
	asks, err := parseBookLevels(raw.Asks)
	if err != nil {
		return 0, timeline.BookL2Payload{}, err
	}
	return raw.LastUpdateID, timeline.BookL2Payload{Bids: bids, Asks: asks}, nil
}

func parseDepthUpdate(body []byte) (wireDepthUpdate, timeline.BookL2Payload, error) {
	var raw wireDepthUpdate
	if err := json.Unmarshal(body, &raw); err != nil {
		return wireDepthUpdate{}, timeline.BookL2Payload{}, err
	}
	bids, err := parseBookLevels(raw.Bids)
	if err != nil {
		return wireDepthUpdate{}, timeline.BookL2Payload{}, err
	}
	asks, err := parseBookLevels(raw.Asks)
	if err != nil {
		return wireDepthUpdate{}, timeline.BookL2Payload{}, err
	}
	return raw, timeline.BookL2Payload{Bids: bids, Asks: asks}, nil
}

func parseBookLevels(raw [][]string) ([]timeline.BookLevel, error) {
	out := make([]timeline.BookLevel, 0, len(raw))
	for _, pair := range raw {
		if len(pair) < 2 {
			return nil, fmt.Errorf("%w: invalid book level len=%d", ErrAPIRejected, len(pair))
		}
		px, err := parseBinanceDecimal(pair[0])
		if err != nil {
			return nil, err
		}
		qty, err := parseBinanceDecimal(pair[1])
		if err != nil {
			return nil, err
		}
		out = append(out, timeline.BookLevel{Price: px, Qty: qty})
	}
	return out, nil
}
