package sim

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/KimSeogyu/parangsae/internal/execution"
	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/instrument"
	"github.com/KimSeogyu/parangsae/internal/ledger"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

const (
	accountSchema          = "parangsae-sim-account/3"
	maxAccountBytes  int64 = 64 << 20
	brokerIDTemplate       = "SIM%010d"
)

var (
	ErrAccountMissing  = errors.New("sim: simulated account file does not exist")
	ErrAccountExists   = errors.New("sim: simulated account file already exists")
	ErrAccountCorrupt  = errors.New("sim: simulated account file is corrupt")
	ErrNotSimAccount   = errors.New("sim: file is not a simulated account")
	ErrCorporateAction = errors.New("sim: a held symbol had a split, a capital change, or an adjustment that cannot be told apart from one; this simulated account cannot continue, start a new one with its own --sim-account, --wal and --ledger-state")
	ErrMarketData      = errors.New("sim: market data cannot be trusted for a simulated fill")
)

type fill struct {
	QtyTicks      int64              `json:"qty_ticks"`
	PriceTicks    int64              `json:"price_ticks"`
	NotionalTicks int64              `json:"notional_ticks"`
	FeeTicks      int64              `json:"fee_ticks"`
	TaxTicks      int64              `json:"tax_ticks"`
	BookedAtUs    timeline.UtcMicros `json:"booked_at_us"`
}

type order struct {
	ClientOrderID   string               `json:"client_order_id"`
	BrokerOrderID   string               `json:"broker_order_id"`
	Symbol          string               `json:"symbol"`
	Market          instrument.Market    `json:"market"`
	Side            ledger.Side          `json:"side"`
	Call            marketCall           `json:"call"`
	Session         timeline.Date        `json:"session"`
	AcceptedAtUs    timeline.UtcMicros   `json:"accepted_at_us"`
	QtyTicks        int64                `json:"qty_ticks"`
	LimitPriceTicks int64                `json:"limit_price_ticks"`
	UpperLimitTicks int64                `json:"upper_limit_ticks"`
	LowerLimitTicks int64                `json:"lower_limit_ticks"`
	State           execution.OrderState `json:"state"`
	Fill            fill                 `json:"fill"`
	EndReason       string               `json:"end_reason,omitempty"`
}

func (o order) remainingTicks() int64 { return o.QtyTicks - o.Fill.QtyTicks }

func (o order) isLimit() bool { return o.LimitPriceTicks != 0 }

func (o order) isOpen() bool {
	return o.State == execution.StateAcked || o.State == execution.StatePartiallyFilled
}

type holding struct {
	Market   instrument.Market `json:"market"`
	QtyTicks int64             `json:"qty_ticks"`
}

type accountState struct {
	Schema           string               `json:"schema"`
	InitialCashTicks int64                `json:"initial_cash_ticks"`
	CashTicks        int64                `json:"cash_ticks"`
	Holdings         map[string]holding   `json:"holdings"`
	Orders           []order              `json:"orders"`
	ReleasedSales    []heldSpan           `json:"released_sales"`
	Distributions    []bookedDistribution `json:"distributions"`
}

func (s accountState) clone() accountState {
	s.Holdings = maps.Clone(s.Holdings)
	s.Orders = slices.Clone(s.Orders)
	s.ReleasedSales = slices.Clone(s.ReleasedSales)
	s.Distributions = slices.Clone(s.Distributions)
	return s
}

func cashEffectTicks(side ledger.Side, f fill) (int64, error) {
	cost, err := fixed.CheckedAdd(f.FeeTicks, f.TaxTicks)
	if err != nil {
		return 0, err
	}
	if side == ledger.SideBuy {
		out, err := fixed.CheckedAdd(f.NotionalTicks, cost)
		return -out, err
	}
	return fixed.CheckedSub(f.NotionalTicks, cost)
}

func (s *accountState) book(idx int, f fill) error {
	o := &s.Orders[idx]
	effect, err := cashEffectTicks(o.Side, f)
	if err != nil {
		return err
	}
	cash, err := fixed.CheckedAdd(s.CashTicks, effect)
	if err != nil {
		return err
	}
	if cash < 0 {
		return fmt.Errorf("%w: the fill of %s costs more than the simulated cash", ErrMarketData, o.ClientOrderID)
	}
	if o.Side == ledger.SideBuy {
		err = s.addShares(*o, f.QtyTicks)
	} else {
		err = s.removeShares(*o, f.QtyTicks)
	}
	if err != nil {
		return err
	}
	s.CashTicks = cash
	o.Fill = f
	o.State = execution.StatePartiallyFilled
	if o.remainingTicks() == 0 {
		o.State = execution.StateFilled
	}
	return nil
}

func (s *accountState) addShares(o order, qtyTicks int64) error {
	held, err := fixed.CheckedAdd(s.Holdings[o.Symbol].QtyTicks, qtyTicks)
	if err != nil {
		return err
	}
	s.Holdings[o.Symbol] = holding{Market: o.Market, QtyTicks: held}
	return nil
}

func (s *accountState) removeShares(o order, qtyTicks int64) error {
	h := s.Holdings[o.Symbol]
	if qtyTicks > h.QtyTicks {
		return fmt.Errorf("%w: the fill of %s sells more than is held", ErrMarketData, o.ClientOrderID)
	}
	h.QtyTicks -= qtyTicks
	s.Holdings[o.Symbol] = h
	if h.QtyTicks == 0 {
		delete(s.Holdings, o.Symbol)
	}
	return nil
}

func readAccount(path string) (accountState, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return accountState{}, fmt.Errorf("%w: %s", ErrAccountMissing, path)
	}
	if err != nil {
		return accountState{}, err
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxAccountBytes+1))
	_ = f.Close()
	if err != nil {
		return accountState{}, err
	}
	if int64(len(raw)) > maxAccountBytes {
		return accountState{}, fmt.Errorf("%w: %s exceeds %d bytes", ErrAccountCorrupt, path, maxAccountBytes)
	}
	return decodeAccount(raw)
}

func decodeAccount(raw []byte) (accountState, error) {
	var header struct {
		Schema string `json:"schema"`
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return accountState{}, fmt.Errorf("%w: %w", ErrAccountCorrupt, err)
	}
	if header.Schema != accountSchema {
		return accountState{}, fmt.Errorf("%w: schema %q, want %q", ErrNotSimAccount, header.Schema, accountSchema)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var s accountState
	if err := dec.Decode(&s); err != nil {
		return accountState{}, fmt.Errorf("%w: %w", ErrAccountCorrupt, err)
	}
	if err := requireLimitPrices(raw); err != nil {
		return accountState{}, fmt.Errorf("%w: %w", ErrAccountCorrupt, err)
	}
	if err := s.verify(); err != nil {
		return accountState{}, fmt.Errorf("%w: %w", ErrAccountCorrupt, err)
	}
	return s, nil
}

func requireLimitPrices(raw []byte) error {
	var account struct {
		Orders []struct {
			LimitPriceTicks *int64 `json:"limit_price_ticks"`
		} `json:"orders"`
	}
	if err := json.Unmarshal(raw, &account); err != nil {
		return err
	}
	for i, o := range account.Orders {
		if o.LimitPriceTicks == nil {
			return fmt.Errorf("order %d has no limit_price_ticks; a market order states 0", i+1)
		}
	}
	return nil
}
