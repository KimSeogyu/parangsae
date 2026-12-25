package spec

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

type Env string

const (
	EnvBacktest Env = "backtest"
	EnvPaper    Env = "paper"
	EnvLive     Env = "live"

	VenueIDKRX         VenueID = "KRX"
	VenueIDBinance     VenueID = "BINANCE"
	VenueIDUS          VenueID = "US"
	VenueIDHyperliquid VenueID = "HYPERLIQUID"
	VenueIDFX          VenueID = "FX"
	VenueIDRegime      VenueID = "REGIME"

	MarketEquity MarketType = "equity"
	MarketETF    MarketType = "etf"
	MarketSpot   MarketType = "spot"
	MarketPerp   MarketType = "perp"
	MarketFX     MarketType = "fx"
	MarketRegime MarketType = "regime"

	BoardKOSPI  Board = "KOSPI"
	BoardKOSDAQ Board = "KOSDAQ"
	BoardETF    Board = "ETF"
	BoardSPOT   Board = "SPOT"
	BoardPERP   Board = "PERP"
	BoardUS     Board = "US"
	BoardFX     Board = "FX"

	AssetKRXEquity       AssetClass = "KRX_EQUITY"
	AssetCryptoSpotPerp  AssetClass = "CRYPTO_SPOT_PERP"
	AssetTokenizedEquity AssetClass = "TOKENIZED_EQUITY"
	AssetUSEquity        AssetClass = "US_EQUITY"

	AssetKRW  AssetID = "KRW"
	AssetUSD  AssetID = "USD"
	AssetUSDT AssetID = "USDT"
	AssetUSDC AssetID = "USDC"
	AssetBNB  AssetID = "BNB"

	ReturnInterval1D ReturnInterval = "1d"
	ReturnInterval1H ReturnInterval = "1h"

	LiquidityAuto      LiquidityPolicy = "auto"
	LiquidityVolumeCap LiquidityPolicy = "volume_cap"
	LiquidityETFLP     LiquidityPolicy = "etf_lp"

	BarSessionRegular  BarSession = "regular"
	BarSessionNXTPre   BarSession = "nxt_pre"
	BarSessionNXTAfter BarSession = "nxt_after"
)

type (
	VenueID         string
	MarketType      string
	Board           string
	AssetClass      string
	AssetID         string
	ReturnInterval  string
	LiquidityPolicy string
	BarSession      string
)

func (e Env) Valid() bool { return e == EnvBacktest || e == EnvPaper || e == EnvLive }
func (m MarketType) Valid() bool {
	return m == MarketEquity || m == MarketETF || m == MarketSpot || m == MarketPerp || m == MarketFX || m == MarketRegime
}
func (b Board) Valid() bool {
	return b == BoardKOSPI || b == BoardKOSDAQ || b == BoardETF || b == BoardSPOT || b == BoardPERP || b == BoardUS || b == BoardFX
}
func (a AssetClass) Valid() bool {
	return a == AssetKRXEquity || a == AssetCryptoSpotPerp || a == AssetTokenizedEquity || a == AssetUSEquity
}

func ParseEnv(raw string) (Env, error) {
	e := Env(strings.TrimSpace(raw))
	if !e.Valid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidID, raw)
	}
	return e, nil
}

var ErrInvalidID = errors.New("spec: invalid identifier")

type Realm struct {
	Env       Env
	VenueID   VenueID
	AccountID string
}

func isValidAccountID(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !alnum && (i == 0 || c != '_') {
			return false
		}
	}
	return true
}

func hasForbiddenPathComponent(s string) bool {
	return s == "" || s == "." || s == ".." || strings.ContainsRune(s, '/') || strings.ContainsRune(s, '\\')
}

func (r Realm) Validate() error {
	if !r.Env.Valid() {
		return fmt.Errorf("%w: env %q", ErrInvalidID, r.Env)
	}
	if hasForbiddenPathComponent(string(r.VenueID)) {
		return fmt.Errorf("%w: venue %q", ErrInvalidID, r.VenueID)
	}
	if !isValidAccountID(r.AccountID) {
		return fmt.Errorf("%w: account %q", ErrInvalidID, r.AccountID)
	}
	return nil
}

func (r Realm) String() string {
	if r.Env == "" && r.VenueID == "" && r.AccountID == "" {
		return ""
	}
	return string(r.Env) + "/" + string(r.VenueID) + "/" + r.AccountID
}

func ParseRealm(raw string) (Realm, error) {
	parts := strings.Split(raw, "/")
	if len(parts) != 3 {
		return Realm{}, fmt.Errorf("%w: realm %q", ErrInvalidID, raw)
	}
	r := Realm{Env: Env(parts[0]), VenueID: VenueID(parts[1]), AccountID: parts[2]}
	if err := r.Validate(); err != nil {
		return Realm{}, err
	}
	return r, nil
}

func (r Realm) MarshalText() ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return []byte(r.String()), nil
}

func (r *Realm) UnmarshalText(text []byte) error {
	parsed, err := ParseRealm(string(text))
	if err != nil {
		return err
	}
	*r = parsed
	return nil
}

type InstrumentID struct {
	VenueID      VenueID
	MarketType   MarketType
	NativeSymbol string
}

func (id InstrumentID) IsZero() bool {
	return id.VenueID == "" && id.MarketType == "" && id.NativeSymbol == ""
}

func (id InstrumentID) Validate() error {
	v, m, s := string(id.VenueID), string(id.MarketType), id.NativeSymbol
	if v == "" || m == "" || s == "" {
		return fmt.Errorf("%w: empty component in %q", ErrInvalidID, id.String())
	}
	if strings.ContainsRune(v, ':') || strings.ContainsRune(m, ':') || strings.ContainsRune(s, ':') {
		return fmt.Errorf("%w: ':' forbidden in %q", ErrInvalidID, id.String())
	}
	if !id.MarketType.Valid() {
		return fmt.Errorf("%w: market type %q", ErrInvalidID, id.MarketType)
	}
	return nil
}

func (id InstrumentID) String() string {
	if id.IsZero() {
		return ""
	}
	return string(id.VenueID) + ":" + string(id.MarketType) + ":" + id.NativeSymbol
}

func ParseInstrumentID(raw string) (InstrumentID, error) {
	parts := strings.Split(raw, ":")
	if len(parts) != 3 {
		return InstrumentID{}, fmt.Errorf("%w: instrument id %q", ErrInvalidID, raw)
	}
	id := InstrumentID{VenueID: VenueID(parts[0]), MarketType: MarketType(parts[1]), NativeSymbol: parts[2]}
	if err := id.Validate(); err != nil {
		return InstrumentID{}, err
	}
	return id, nil
}

func (id InstrumentID) MarshalText() ([]byte, error) {
	if id.IsZero() {
		return []byte(""), nil
	}
	if err := id.Validate(); err != nil {
		return nil, err
	}
	return []byte(id.String()), nil
}

func (id *InstrumentID) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*id = InstrumentID{}
		return nil
	}
	parsed, err := ParseInstrumentID(string(text))
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}

type InternedInstrument struct {
	Key   uint32       `json:"key"`
	ID    InstrumentID `json:"instrument_id"`
	Board Board        `json:"board"`
}

type InstrumentInterner interface {
	InstrumentByKey(key uint32) (InstrumentID, bool)
	KeyFor(id InstrumentID) (uint32, bool)
	BoardFor(id InstrumentID) (Board, bool)
	Entries() []InternedInstrument
}

type MutableInterner interface {
	InstrumentInterner
	Intern(id InstrumentID, board Board) uint32
}

type mutableInterner struct {
	byKey   map[uint32]InstrumentID
	byID    map[InstrumentID]uint32
	boards  map[InstrumentID]Board
	nextKey uint32
}

func NewMutableInternerFrom(base InstrumentInterner) MutableInterner {
	m := &mutableInterner{
		byKey:   make(map[uint32]InstrumentID),
		byID:    make(map[InstrumentID]uint32),
		boards:  make(map[InstrumentID]Board),
		nextKey: 1,
	}
	if base == nil {
		return m
	}
	var maxKey uint32
	for _, e := range base.Entries() {
		if e.Key == 0 || e.ID.IsZero() {
			continue
		}
		m.byKey[e.Key] = e.ID
		m.byID[e.ID] = e.Key
		m.boards[e.ID] = e.Board
		if e.Key > maxKey {
			maxKey = e.Key
		}
	}
	m.nextKey = maxKey + 1
	return m
}

func (m *mutableInterner) InstrumentByKey(key uint32) (InstrumentID, bool) {
	id, ok := m.byKey[key]
	return id, ok
}

func (m *mutableInterner) KeyFor(id InstrumentID) (uint32, bool) {
	key, ok := m.byID[id]
	return key, ok
}

func (m *mutableInterner) BoardFor(id InstrumentID) (Board, bool) {
	b, ok := m.boards[id]
	return b, ok
}

func (m *mutableInterner) Entries() []InternedInstrument {
	out := make([]InternedInstrument, 0, len(m.byKey))
	for k, id := range m.byKey {
		out = append(out, InternedInstrument{Key: k, ID: id, Board: m.boards[id]})
	}
	slices.SortFunc(out, func(a, b InternedInstrument) int {
		if a.Key < b.Key {
			return -1
		}
		if a.Key > b.Key {
			return 1
		}
		return 0
	})
	return out
}

func (m *mutableInterner) Intern(id InstrumentID, board Board) uint32 {
	if id.IsZero() {
		return 0
	}
	if key, ok := m.byID[id]; ok {
		if board != "" && m.boards[id] == "" {
			m.boards[id] = board
		}
		return key
	}
	key := m.nextKey
	m.nextKey++
	m.byKey[key] = id
	m.byID[id] = key
	m.boards[id] = board
	return key
}
