package main

import (
	"errors"
	"fmt"

	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

var ErrMarketTickGridMismatch = errors.New("reconcile: traded prices are off the tick grid of the declared market but on the grid of the other KRX market")

func otherKRXStockBoard(board spec.Board) (spec.Board, bool) {
	switch board {
	case spec.BoardKOSPI:
		return spec.BoardKOSDAQ, true
	case spec.BoardKOSDAQ:
		return spec.BoardKOSPI, true
	default:
		return "", false
	}
}

func formatKRXBoardLabel(board spec.Board) string {
	switch board {
	case spec.BoardKOSPI:
		return "KRX_KOSPI"
	case spec.BoardKOSDAQ:
		return "KRX_KOSDAQ"
	case spec.BoardETF:
		return "KRX_ETF"
	default:
		return string(board)
	}
}

func rejectWrongMarketTickGrid(req reconcileRequest, bars []timeline.BarPayload) error {
	other, ok := otherKRXStockBoard(req.board)
	if !ok {
		return nil
	}
	for _, b := range bars {
		if isBarHalted(b) || isBarOnKRXTickGrid(b, req.board, b.Date) || !isBarOnKRXTickGrid(b, other, b.Date) {
			continue
		}
		return fmt.Errorf("%w: %s %s is declared %s but its prices fit only %s; pass the market explicitly with --symbols or --market-map", ErrMarketTickGridMismatch, req.symbol, b.Date.ISO(), formatKRXBoardLabel(req.board), formatKRXBoardLabel(other))
	}
	return nil
}
