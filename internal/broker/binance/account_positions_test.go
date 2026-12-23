package binance

import (
	"context"
	"errors"
	"testing"

	"github.com/KimSeogyu/parangsae/internal/execution"
)

func TestPerpAccountRefusesTwoOpenLegsOfOneSymbol(t *testing.T) {
	m, srv := newMockBinanceExchange(t)
	m.perpAccount = `{"assets":[{"asset":"USDT","walletBalance":"100"}],"positions":[{"symbol":"BTCUSDT","positionSide":"SHORT","positionAmt":"-3"},{"symbol":"BTCUSDT","positionSide":"LONG","positionAmt":"1"}]}`
	state, err := newTestClient(t, srv, VenuePerp, execution.ModePaper).FetchAccountState(context.Background())
	if !errors.Is(err, execution.ErrPayloadInvalid) {
		t.Fatalf("want ErrPayloadInvalid, got positions=%v err=%v", state.SignedPositions, err)
	}
}

func TestPerpAccountAcceptsOneOpenLegBesideFlatRows(t *testing.T) {
	m, srv := newMockBinanceExchange(t)
	m.perpAccount = `{"assets":[{"asset":"USDT","walletBalance":"100"}],"positions":[{"symbol":"BTCUSDT","positionSide":"BOTH","positionAmt":"0"},{"symbol":"BTCUSDT","positionSide":"SHORT","positionAmt":"-3"},{"symbol":"BTCUSDT","positionSide":"LONG","positionAmt":"0"}]}`
	state, err := newTestClient(t, srv, VenuePerp, execution.ModePaper).FetchAccountState(context.Background())
	if err != nil || state.SignedPositions["BTCUSDT"].Ticks() != -300_000_000 {
		t.Fatalf("want short 3, got positions=%v err=%v", state.SignedPositions, err)
	}
}
