package main

import (
	"fmt"
	"strings"

	"github.com/KimSeogyu/parangsae/internal/spec"
)

func parseUniverseAndBoards(raw string, venue spec.VenueID) ([]spec.InstrumentID, map[spec.InstrumentID]spec.Board, error) {
	parts := strings.Split(raw, ",")
	out := make([]spec.InstrumentID, 0, len(parts))
	boards := make(map[spec.InstrumentID]spec.Board)
	seen := make(map[spec.InstrumentID]bool, len(parts))
	for _, tok := range parts {
		parsed, err := parseOneUniverseToken(tok, venue)
		if err != nil {
			return nil, nil, err
		}
		if !parsed.ok || seen[parsed.id] {
			continue
		}
		seen[parsed.id] = true
		out = append(out, parsed.id)
		if parsed.board != "" {
			boards[parsed.id] = parsed.board
		}
	}
	if len(out) == 0 {
		return nil, nil, fmt.Errorf("--universe cannot be empty")
	}
	return out, boards, nil
}

type parsedUniverseToken struct {
	id    spec.InstrumentID
	board spec.Board
	ok    bool
}

func parseOneUniverseToken(raw string, venue spec.VenueID) (parsedUniverseToken, error) {
	tok := strings.TrimSpace(raw)
	if tok == "" {
		return parsedUniverseToken{}, nil
	}
	segs := strings.Split(tok, ":")
	if len(segs) != 3 && len(segs) != 4 {
		return parsedUniverseToken{}, fmt.Errorf("invalid universe entry %q: want <venue>:<market_type>:<native_symbol>[:<board>]", tok)
	}
	id, err := spec.ParseInstrumentID(strings.Join(segs[:3], ":"))
	if err != nil {
		return parsedUniverseToken{}, err
	}
	if venue != "" && id.VenueID != venue {
		return parsedUniverseToken{}, fmt.Errorf("universe instrument %s does not belong to --venue %s", id, venue)
	}
	board := defaultBoardForMarket(id.VenueID, id.MarketType)
	if len(segs) == 4 {
		explicit := spec.Board(strings.ToUpper(strings.TrimSpace(segs[3])))
		if err := validateInstrumentBoard(id, explicit); err != nil {
			return parsedUniverseToken{}, err
		}
		board = explicit
	}
	return parsedUniverseToken{id: id, board: board, ok: true}, nil
}

func defaultBoardForMarket(venue spec.VenueID, mkt spec.MarketType) spec.Board {
	switch {
	case venue == spec.VenueIDKRX && mkt == spec.MarketETF:
		return spec.BoardETF
	case venue == spec.VenueIDBinance && mkt == spec.MarketSpot:
		return spec.BoardSPOT
	case (venue == spec.VenueIDBinance || venue == spec.VenueIDHyperliquid) && mkt == spec.MarketPerp:
		return spec.BoardPERP
	default:
		return ""
	}
}

func validateInstrumentBoard(id spec.InstrumentID, board spec.Board) error {
	switch id.MarketType {
	case spec.MarketEquity:
		if board != spec.BoardKOSPI && board != spec.BoardKOSDAQ && board != spec.BoardUS {
			return fmt.Errorf("invalid board %q for equity %s", board, id)
		}
	case spec.MarketETF:
		if board != spec.BoardETF {
			return fmt.Errorf("invalid board %q for etf %s", board, id)
		}
	case spec.MarketSpot:
		if board != spec.BoardSPOT {
			return fmt.Errorf("invalid board %q for spot %s", board, id)
		}
	case spec.MarketPerp:
		if board != spec.BoardPERP {
			return fmt.Errorf("invalid board %q for perp %s", board, id)
		}
	}
	return nil
}
