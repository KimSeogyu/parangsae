// Package main buys a synthetic US stock and holds it through a 4:1 split and a cash dividend.
package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"log"

	"github.com/KimSeogyu/parangsae/court"
	"github.com/KimSeogyu/parangsae/data"
	"github.com/KimSeogyu/parangsae/engine"
	"github.com/KimSeogyu/parangsae/fixed"
	"github.com/KimSeogyu/parangsae/instrument"
	"github.com/KimSeogyu/parangsae/strategy"
)

const symbol = "DEMO"

//go:embed sample.jsonl
var sampleJSONL []byte

type buyAndHold struct {
	ordered bool
	shares  float64
}

func (*buyAndHold) Name() string { return "buy_and_hold" }

func (s *buyAndHold) OnBar(ctx *strategy.Context) ([]strategy.Order, error) {
	s.shares = ctx.PositionQty(symbol)
	if s.ordered {
		return nil, nil
	}
	order, err := strategy.MarketBuy(symbol, 1000)
	if err != nil {
		return nil, err
	}
	s.ordered = true
	return []strategy.Order{order}, nil
}

func main() {
	stream, err := data.LoadStreamJSONL(bytes.NewReader(sampleJSONL))
	if err != nil {
		log.Fatal(err)
	}
	cfg := engine.DefaultConfig(instrument.MarketUS)
	holder := &buyAndHold{}
	res, err := engine.Run(stream, holder, cfg)
	if err != nil {
		log.Fatal(err)
	}
	for _, trade := range res.TradePnLs() {
		fmt.Printf("bought 1000 shares, hold %.0f, profit with the dividend %s\n", holder.shares, fixed.FormatDecimal(trade.NetPnL.Ticks()))
	}
	verdict, err := court.Judge(court.Request{
		HypothesisID:    "split_and_dividend_demo",
		Stream:          stream,
		StrategyFactory: func() strategy.Strategy { return &buyAndHold{} },
		Config:          cfg,
		Track:           court.TrackBetaAudit,
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print(court.FormatVerdict(verdict))
}
