package spec

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestEnvRealmInstrumentIDAndInterner(t *testing.T) {
	for _, e := range []Env{EnvBacktest, EnvPaper, EnvLive} {
		parsed, err := ParseEnv(string(e))
		if err != nil || parsed != e {
			t.Fatalf("ParseEnv(%q) = (%q, %v)", e, parsed, err)
		}
	}
	if _, err := ParseEnv("staging"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("expected ErrInvalidID for invalid env, got %v", err)
	}

	realm := Realm{Env: EnvPaper, VenueID: VenueIDKRX, AccountID: "acc_krx_01"}
	b, err := json.Marshal(realm)
	if err != nil {
		t.Fatalf("marshal realm: %v", err)
	}
	if string(b) != `"paper/KRX/acc_krx_01"` {
		t.Fatalf("realm json = %s", b)
	}
	var gotRealm Realm
	if err := json.Unmarshal(b, &gotRealm); err != nil || gotRealm != realm {
		t.Fatalf("unmarshal realm = (%+v, %v)", gotRealm, err)
	}
	for _, bad := range []string{"", "paper/KRX", "paper/KRX/BadCaps", "paper/KRX/bad-dash", "paper/../acc", "paper/./acc", "paper/KRX/"} {
		if _, err := ParseRealm(bad); !errors.Is(err, ErrInvalidID) {
			t.Fatalf("ParseRealm(%q) expected ErrInvalidID, got %v", bad, err)
		}
	}
	if (Realm{}).String() != "" {
		t.Fatalf("zero realm String() must be empty")
	}

	id := InstrumentID{VenueID: VenueIDBinance, MarketType: MarketPerp, NativeSymbol: "BTCUSDT"}
	idBytes, err := json.Marshal(id)
	if err != nil || string(idBytes) != `"BINANCE:perp:BTCUSDT"` {
		t.Fatalf("marshal id = (%s, %v)", idBytes, err)
	}
	var gotID InstrumentID
	if err := json.Unmarshal(idBytes, &gotID); err != nil || gotID != id {
		t.Fatalf("unmarshal id = (%+v, %v)", gotID, err)
	}
	var zeroID InstrumentID
	if zb, err := zeroID.MarshalText(); err != nil || len(zb) != 0 {
		t.Fatalf("zero InstrumentID MarshalText = (%q, %v)", zb, err)
	}
	if err := gotID.UnmarshalText([]byte("")); err != nil || !gotID.IsZero() {
		t.Fatalf("empty InstrumentID UnmarshalText = (%+v, %v)", gotID, err)
	}
	for _, bad := range []string{"", "KRX:equity", "KRX:bad:005930", "KR:X:equity:005930"} {
		if _, err := ParseInstrumentID(bad); !errors.Is(err, ErrInvalidID) {
			t.Fatalf("ParseInstrumentID(%q) expected ErrInvalidID, got %v", bad, err)
		}
	}

	m := NewMutableInternerFrom(nil)
	if k := m.Intern(InstrumentID{}, ""); k != 0 {
		t.Fatalf("zero InstrumentID must intern to 0, got %d", k)
	}
	k1 := m.Intern(id, BoardPERP)
	if k1 != 1 {
		t.Fatalf("first non-zero key = %d, want 1", k1)
	}
	if got := m.Intern(id, BoardPERP); got != 1 {
		t.Fatalf("duplicate intern = %d, want 1", got)
	}
	krxID := InstrumentID{VenueID: VenueIDKRX, MarketType: MarketEquity, NativeSymbol: "005930"}
	k2 := m.Intern(krxID, BoardKOSPI)
	if k2 != 2 {
		t.Fatalf("second key = %d, want 2", k2)
	}
	if gotID, ok := m.InstrumentByKey(k2); !ok || gotID != krxID {
		t.Fatalf("InstrumentByKey(%d) = (%+v, %v)", k2, gotID, ok)
	}
	if gotKey, ok := m.KeyFor(id); !ok || gotKey != 1 {
		t.Fatalf("KeyFor = (%d, %v)", gotKey, ok)
	}
	if gotBoard, ok := m.BoardFor(krxID); !ok || gotBoard != BoardKOSPI {
		t.Fatalf("BoardFor = (%q, %v)", gotBoard, ok)
	}
	m2 := NewMutableInternerFrom(m)
	usID := InstrumentID{VenueID: VenueIDUS, MarketType: MarketEquity, NativeSymbol: "AAPL"}
	if k3 := m2.Intern(usID, BoardUS); k3 != 3 {
		t.Fatalf("cloned interner next key = %d, want 3", k3)
	}
	if entries := m2.Entries(); len(entries) != 3 || entries[0].Key != 1 || entries[2].Key != 3 {
		t.Fatalf("unexpected Entries: %+v", entries)
	}
}

func TestOrderEnumsAndCorrelation(t *testing.T) {
	if !SideBuy.Valid() || !SideSell.Valid() || Side("other").Valid() {
		t.Fatalf("Side.Valid mismatch")
	}
	if !OrderMarket.Valid() || !OrderLimit.Valid() || !OrderStopLimit.Valid() || OrderType("iceberg").Valid() {
		t.Fatalf("OrderType.Valid mismatch")
	}
	if !MarginCashOnly.Valid() || !MarginCross.Valid() || !MarginIsolated.Valid() || MarginMode("bad").Valid() {
		t.Fatalf("MarginMode.Valid mismatch")
	}
	if !OrderBookProtocol.Valid() || !OnChainCLOBProtocol.Valid() || ProtocolClass("amm").Valid() {
		t.Fatalf("ProtocolClass.Valid mismatch")
	}
	for _, tif := range []TimeInForce{TIFGTC, TIFIOC, TIFFOK, TIFPostOnly, TIFDay, TIFMOO, TIFMOC} {
		if !tif.Valid() {
			t.Fatalf("expected valid tif %q", tif)
		}
	}
	if TimeInForce("gtd").Valid() {
		t.Fatalf("invalid tif accepted")
	}
	for _, sc := range []SettlementCycle{SettlementT0, SettlementT1, SettlementT2, SettlementSingleSlotFinal} {
		if !sc.Valid() {
			t.Fatalf("expected valid settlement cycle %q", sc)
		}
	}
	if SettlementCycle("T+3").Valid() {
		t.Fatalf("invalid settlement cycle accepted")
	}

	allStates := []OrderState{
		StateNone, StateDispatching, StateSigned, StateCancelSigned, StateSubmitted,
		StateAcked, StatePartialFill, StateFilled, StateCancelPending, StateCanceled,
		StateRejected, StateUnknownSubmit, StateUnknownCancel,
	}
	for _, st := range allStates {
		if !st.Valid() {
			t.Fatalf("state %d must be valid", st)
		}
		b, err := json.Marshal(st)
		if err != nil {
			t.Fatalf("marshal state %d: %v", st, err)
		}
		var out OrderState
		if err := json.Unmarshal(b, &out); err != nil || out != st {
			t.Fatalf("roundtrip state %d (%s) failed: (%d, %v)", st, b, out, err)
		}
	}
	if OrderState(99).Valid() {
		t.Fatalf("invalid OrderState accepted")
	}
	if _, err := OrderState(99).MarshalText(); !errors.Is(err, ErrInvalidOrderEnum) {
		t.Fatalf("expected ErrInvalidOrderEnum, got %v", err)
	}
	if _, err := ParseOrderState("StateBogus"); !errors.Is(err, ErrInvalidOrderEnum) {
		t.Fatalf("expected ErrInvalidOrderEnum on bogus state, got %v", err)
	}

	env := CorrelationEnvelope{
		Realm:          Realm{Env: EnvLive, VenueID: VenueIDKRX, AccountID: "acc_1"},
		SleeveID:       "etf_cta",
		InstrumentID:   InstrumentID{VenueID: VenueIDKRX, MarketType: MarketETF, NativeSymbol: "069500"},
		DecisionTimeUs: 1_700_000_000_000_000,
		IntentID:       "intent-1",
		ClientOrderID:  "cid-1",
		VenueOrderID:   "odno-1",
		VenueFillID:    "fill-1",
		JournalEntryID: "je-1",
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal CorrelationEnvelope: %v", err)
	}
	var envOut CorrelationEnvelope
	if err := json.Unmarshal(raw, &envOut); err != nil || envOut != env {
		t.Fatalf("roundtrip CorrelationEnvelope failed: (%+v, %v)", envOut, err)
	}
}

type stubMarginRule struct{}

func (stubMarginRule) InitialMargin(ctx MarginContext) (fixed.Int128, error) {
	return ctx.MarkPrice, nil
}

func (stubMarginRule) MaintenanceMargin(ctx MarginContext) (fixed.Int128, error) {
	return ctx.MarkPrice, nil
}

type stubPreTradeRule struct{}

func (stubPreTradeRule) CheckEntry(_ PreTradeContext) error { return nil }

type stubPosRule struct{}

func (stubPosRule) MaxPositionAbsQty(_ PositionRiskContext) (*fixed.Int128, error) { return nil, nil }

type stubProvider struct {
	margins  map[VenueID]MarginRule
	pre      []PreTradeRiskRule
	pos      []PositionRiskRule
	valErr   error
	hash     string
	pkgEntry map[string]string
}

func (s stubProvider) MarginRules() map[VenueID]MarginRule     { return s.margins }
func (s stubProvider) PreTradeRiskRules() []PreTradeRiskRule   { return s.pre }
func (s stubProvider) PositionRiskRules() []PositionRiskRule   { return s.pos }
func (s stubProvider) ValidateRunConfig(_ string, _ int) error { return s.valErr }
func (s stubProvider) AssetSpecCodeSHA256() string             { return s.hash }

type stubContributor struct {
	stubProvider
}

func (s stubContributor) AssetSpecCodeEntries() map[string]string { return s.pkgEntry }

func TestCombineAssetSpecProviders(t *testing.T) {
	empty, err := CombineAssetSpecProviders(nil)
	if err != nil || empty.AssetSpecCodeSHA256() != "" {
		t.Fatalf("empty combine = (%q, %v)", empty.AssetSpecCodeSHA256(), err)
	}
	pSingle := stubProvider{hash: "abcd"}
	cSingle, err := CombineAssetSpecProviders(pSingle)
	if err != nil || cSingle.AssetSpecCodeSHA256() != "abcd" {
		t.Fatalf("single raw hash = (%q, %v)", cSingle.AssetSpecCodeSHA256(), err)
	}
	pA := stubContributor{stubProvider{
		margins:  map[VenueID]MarginRule{VenueIDHyperliquid: stubMarginRule{}},
		pre:      []PreTradeRiskRule{stubPreTradeRule{}},
		pkgEntry: map[string]string{"internal/hlmargin": "1111"},
	}}
	pB := stubContributor{stubProvider{
		pos:      []PositionRiskRule{stubPosRule{}},
		pkgEntry: map[string]string{"internal/tokenizedspec": "2222"},
	}}
	pRaw := stubProvider{hash: "3333"}
	combined, err := CombineAssetSpecProviders(pA, nil, pB, pRaw)
	if err != nil {
		t.Fatalf("combine failed: %v", err)
	}
	if len(combined.MarginRules()) != 1 || len(combined.PreTradeRiskRules()) != 1 || len(combined.PositionRiskRules()) != 1 {
		t.Fatalf("unexpected combined rules counts")
	}
	if err := combined.ValidateRunConfig("1h", 1); err != nil {
		t.Fatalf("ValidateRunConfig failed: %v", err)
	}
	if len(combined.AssetSpecCodeSHA256()) != 64 {
		t.Fatalf("expected 64-hex combined sha256, got %q", combined.AssetSpecCodeSHA256())
	}

	if _, err := CombineAssetSpecProviders(pA, pA); err == nil {
		t.Fatalf("expected duplicate venue margin rule error")
	}
	pConflict := stubContributor{stubProvider{pkgEntry: map[string]string{"internal/hlmargin": "9999"}}}
	if _, err := CombineAssetSpecProviders(pA, pConflict); err == nil {
		t.Fatalf("expected conflicting package hash error")
	}
	pErr := stubProvider{valErr: errors.New("bad config")}
	cErr, err := CombineAssetSpecProviders(pErr)
	if err != nil {
		t.Fatalf("combine with valErr failed: %v", err)
	}
	if err := cErr.ValidateRunConfig("1d", 1); err == nil {
		t.Fatalf("expected ValidateRunConfig error")
	}
}

func TestLoadSpecMarketsAndResolution(t *testing.T) {
	reg, err := LoadRegistry(filepath.Join("..", "..", "spec", "markets"))
	if err != nil {
		t.Fatalf("LoadRegistry spec/markets failed: %v", err)
	}

	krxVenue, err := reg.Venue(VenueIDKRX)
	if err != nil {
		t.Fatalf("Venue(KRX): %v", err)
	}
	if HaircutOrDefault(krxVenue.MarginCollateralHaircutBps, AssetKRW).Int64() != 0 {
		t.Fatalf("KRW haircut must be 0")
	}
	if HaircutOrDefault(krxVenue.MarginCollateralHaircutBps, AssetBNB).Int64() != fixed.BpsDenom {
		t.Fatalf("unregistered asset haircut must default to 10000")
	}
	if _, err := reg.Venue(VenueID("UNKNOWN")); !errors.Is(err, ErrUnknownVenue) {
		t.Fatalf("expected ErrUnknownVenue, got %v", err)
	}

	btcPerp := InstrumentID{VenueID: VenueIDBinance, MarketType: MarketPerp, NativeSymbol: "BTCUSDT"}
	inst, err := reg.Instrument(btcPerp, "")
	if err != nil || inst.Board != BoardPERP {
		t.Fatalf("static unique board='' failed: (%+v, %v)", inst, err)
	}
	if _, err := reg.Instrument(btcPerp, BoardSPOT); !errors.Is(err, ErrUnknownInstrument) {
		t.Fatalf("mismatched static board expected ErrUnknownInstrument, got %v", err)
	}

	samsung := InstrumentID{VenueID: VenueIDKRX, MarketType: MarketEquity, NativeSymbol: "005930"}
	if _, err := reg.Instrument(samsung, ""); !errors.Is(err, ErrBoardRequired) {
		t.Fatalf("dynamic KRX without board expected ErrBoardRequired, got %v", err)
	}
	sInst, err := reg.Instrument(samsung, BoardKOSPI)
	if err != nil || sInst.InstrumentID != samsung || sInst.UnderlyingCode != "005930" || sInst.BaseCurrency != "005930" {
		t.Fatalf("dynamic KRX resolve mismatch: (%+v, %v)", sInst, err)
	}

	wildcard := InstrumentID{VenueID: VenueIDKRX, MarketType: MarketETF, NativeSymbol: "*"}
	if _, err := reg.Instrument(wildcard, BoardETF); !errors.Is(err, ErrUnknownInstrument) {
		t.Fatalf("direct wildcard query expected ErrUnknownInstrument, got %v", err)
	}

	preCutover := time.Date(2023, time.January, 24, 14, 59, 59, 0, time.UTC).UnixMicro()
	postCutover := time.Date(2023, time.January, 24, 15, 0, 0, 0, time.UTC).UnixMicro()
	preL, err := reg.ListingAt(samsung, BoardKOSPI, preCutover)
	if err != nil || preL.TickTable[1].MinPrice.String() != "1000" {
		t.Fatalf("pre-cutover KOSPI listing mismatch: (%+v, %v)", preL, err)
	}
	postL, err := reg.ListingAt(samsung, BoardKOSPI, postCutover)
	if err != nil || postL.TickTable[1].MinPrice.String() != "2000" {
		t.Fatalf("post-cutover KOSPI listing mismatch: (%+v, %v)", postL, err)
	}
	spans, err := reg.ListingsInRange(samsung, BoardKOSPI, preCutover, postCutover+1)
	if err != nil || len(spans) != 2 {
		t.Fatalf("ListingsInRange across cutover = (%d, %v), want 2", len(spans), err)
	}

	etfID := InstrumentID{VenueID: VenueIDKRX, MarketType: MarketETF, NativeSymbol: "069500"}
	preETF := time.Date(2023, time.December, 10, 14, 59, 59, 0, time.UTC).UnixMicro()
	postETF := time.Date(2023, time.December, 10, 15, 0, 0, 0, time.UTC).UnixMicro()
	etf1, err := reg.ListingAt(etfID, BoardETF, preETF)
	if err != nil || len(etf1.TickTable) != 1 || etf1.TickTable[0].TickSize.String() != "5" {
		t.Fatalf("pre-cutover ETF listing mismatch: (%+v, %v)", etf1, err)
	}
	etf2, err := reg.ListingAt(etfID, BoardETF, postETF)
	if err != nil || len(etf2.TickTable) != 2 || etf2.TickTable[0].TickSize.String() != "1" {
		t.Fatalf("post-cutover ETF listing mismatch: (%+v, %v)", etf2, err)
	}

	rtKRX := InstrumentID{VenueID: VenueIDKRX, MarketType: MarketEquity, NativeSymbol: "247540.RT"}
	if _, err := reg.Instrument(rtKRX, ""); !errors.Is(err, ErrBoardRequired) {
		t.Fatalf("KRX .RT without board expected ErrBoardRequired, got %v", err)
	}
	rtInst, err := reg.Instrument(rtKRX, BoardKOSDAQ)
	if err != nil || rtInst.BaseCurrency != "247540.RT" || rtInst.UnderlyingCode != "247540" {
		t.Fatalf("KRX .RT inst mismatch: (%+v, %v)", rtInst, err)
	}
	rtList, err := reg.ListingAt(rtKRX, BoardKOSDAQ, postCutover)
	if err != nil || rtList.MarginMode != MarginCashOnly || rtList.AllowShort || rtList.InstrumentID != rtKRX {
		t.Fatalf("KRX .RT listing mismatch: (%+v, %v)", rtList, err)
	}
	rtUS := InstrumentID{VenueID: VenueIDUS, MarketType: MarketEquity, NativeSymbol: "AAPL.RT"}
	if _, err := reg.ListingAt(rtUS, "", postCutover); err != nil {
		t.Fatalf("US .RT with empty board failed: %v", err)
	}
	badRT := InstrumentID{VenueID: VenueIDBinance, MarketType: MarketPerp, NativeSymbol: "BTCUSDT.RT"}
	if _, err := reg.Instrument(badRT, ""); !errors.Is(err, ErrUnknownInstrument) {
		t.Fatalf("perp .RT expected ErrUnknownInstrument, got %v", err)
	}
	before2013 := time.Date(2012, time.January, 1, 0, 0, 0, 0, time.UTC).UnixMicro()
	if _, err := reg.ListingAt(samsung, BoardKOSPI, before2013); !errors.Is(err, ErrNoActiveListing) {
		t.Fatalf("pre-2013 expected ErrNoActiveListing, got %v", err)
	}
}

func TestRegistryMultiBoardAndValidationFailures(t *testing.T) {
	baseV := VenueSpec{
		VenueID:                      VenueIDUS,
		ProtocolClass:                OrderBookProtocol,
		SettlementCycle:              SettlementT1,
		DefaultFeeAsset:              AssetUSD,
		AccountBaseCurrency:          AssetUSD,
		MarginCollateralHaircutBps:   map[AssetID]fixed.Bps{AssetUSD: fixed.BpsZero},
		MarketOrderReserveBufferBps:  fixed.MustBps(500),
		MaxFXStalenessSessions:       2,
		MaxFeedSilence:               "30s",
		MaxMarkJumpBps:               fixed.MustBps(500),
		ExecutionCalendar:            "NYSE",
		RolloverRule:                 RolloverRule{Timezone: "America/New_York", Hour: 0, Minute: 0},
		AllowedTIFs:                  []TimeInForce{TIFDay},
		RiskFreeRateBpsByCurrency:    map[AssetID]fixed.Bps{AssetUSD: fixed.MustBps(400)},
		AllowedEndpointsByEnv:        map[Env][]EndpointSpec{},
		ReadOrAuthPostEndpointsByEnv: map[Env][]EndpointSpec{},
	}
	baseI := InstrumentSpec{
		InstrumentID:   InstrumentID{VenueID: VenueIDUS, MarketType: MarketEquity, NativeSymbol: "DUAL"},
		Board:          BoardUS,
		AssetClass:     AssetUSEquity,
		UnderlyingCode: "DUAL",
		CorpActions:    []timeline.CorpActionKind{timeline.CorpActionCashDividend},
		BaseCurrency:   "DUAL",
	}
	baseI2 := baseI
	baseI2.Board = BoardSPOT
	one := fixed.ScaleInt128
	tick01, _ := fixed.ParseInt128("0.01")
	baseL := ListingSpec{
		InstrumentID:                  baseI.InstrumentID,
		Board:                         BoardUS,
		EffectiveFrom:                 "2020-01-01T00:00:00Z",
		TickTable:                     []TickBand{{MinPrice: fixed.Int128{}, TickSize: tick01}},
		LotStep:                       one,
		QuoteAsset:                    AssetUSD,
		MarginAsset:                   AssetUSD,
		MarginMode:                    MarginCashOnly,
		MakerFeeBps:                   fixed.MustBps(1),
		TakerFeeBps:                   fixed.MustBps(1),
		SlippageBps:                   fixed.MustBps(5),
		SellTaxSchedule:               "none",
		MaxMarkStalenessSessions:      2,
		UnderlyingReferenceCalendar:   "NYSE",
		ShortMaintenanceCollateralBps: fixed.NewSignedBps(0),
	}
	baseL2 := baseL
	baseL2.Board = BoardSPOT

	reg, err := NewRegistry([]VenueSpec{baseV}, []InstrumentSpec{baseI, baseI2}, []ListingSpec{baseL, baseL2})
	if err != nil {
		t.Fatalf("NewRegistry multi-board failed: %v", err)
	}
	if _, err := reg.Instrument(baseI.InstrumentID, ""); !errors.Is(err, ErrBoardRequired) {
		t.Fatalf("multi-board static without board expected ErrBoardRequired, got %v", err)
	}
	if got, err := reg.Instrument(baseI.InstrumentID, BoardSPOT); err != nil || got.Board != BoardSPOT {
		t.Fatalf("multi-board static resolve failed: (%+v, %v)", got, err)
	}

	if _, err := fixed.NewBps(-1); !errors.Is(err, fixed.ErrInvalidBps) {
		t.Fatalf("NewBps(-1) expected ErrInvalidBps, got %v", err)
	}
	if _, err := fixed.NewBps(10001); !errors.Is(err, fixed.ErrInvalidBps) {
		t.Fatalf("NewBps(10001) expected ErrInvalidBps, got %v", err)
	}

	badBpsFS := fstest.MapFS{
		"venues.json": {Data: []byte(`{"schema_version": 2, "venues": [{
			"venue_id": "US", "protocol_class": "order_book", "settlement_cycle": "T+1",
			"default_fee_asset": "USD", "account_base_currency": "USD",
			"margin_collateral_haircut_bps": {"USD": 10001},
			"market_order_reserve_buffer_bps": 500, "max_fx_staleness_sessions": 2,
			"max_feed_silence": "30s", "max_mark_jump_bps": 500,
			"execution_calendar": "NYSE",
			"rollover_rule": {"timezone": "America/New_York", "hour": 0, "minute": 0},
			"allowed_tifs": ["day"], "risk_free_rate_bps_by_currency": {"USD": 400},
			"allowed_endpoints_by_env": {}, "read_or_auth_post_endpoints_by_env": {}
		}]}`)},
		"instruments.json": {Data: []byte(`{"schema_version": 2, "instruments": []}`)},
		"listings.json":    {Data: []byte(`{"schema_version": 2, "listings": []}`)},
	}
	if _, err := LoadRegistryFS(badBpsFS); !errors.Is(err, fixed.ErrInvalidBps) {
		t.Fatalf("out-of-range Bps in venues JSON expected ErrInvalidBps, got %v", err)
	}

	badStaleVenue := baseV
	badStaleVenue.MaxFXStalenessSessions = 0
	if _, err := NewRegistry([]VenueSpec{badStaleVenue}, nil, nil); err == nil {
		t.Fatalf("expected error for empty FX staleness duration and 0 sessions")
	}

	badShortListing := baseL
	badShortListing.AllowShort = true
	badShortListing.ShortMaturityDays = 90
	badShortListing.ShortMaintenanceCollateralBps = fixed.NewSignedBps(9999)
	if _, err := NewRegistry([]VenueSpec{baseV}, []InstrumentSpec{baseI}, []ListingSpec{badShortListing}); err == nil {
		t.Fatalf("expected error for ShortMaintenanceCollateralBps < 10000")
	}

	badTierListing := baseL
	badTierListing.MarginTiers = []MarginTier{{
		MaxNotional: one,
		IMRBps:      fixed.MustBps(400),
		MMRBps:      fixed.MustBps(500),
		MaxLeverage: one,
	}}
	if _, err := NewRegistry([]VenueSpec{baseV}, []InstrumentSpec{baseI}, []ListingSpec{badTierListing}); err == nil {
		t.Fatalf("expected imr_bps < mmr_bps error")
	}

	overlapA := baseL
	overlapA.EffectiveTo = "2022-01-01T00:00:00Z"
	overlapB := baseL
	overlapB.EffectiveFrom = "2021-06-01T00:00:00Z"
	if _, err := NewRegistry([]VenueSpec{baseV}, []InstrumentSpec{baseI}, []ListingSpec{overlapA, overlapB}); err == nil {
		t.Fatalf("expected overlapping listing error")
	}

	badFS := fstest.MapFS{
		"venues.json":      {Data: []byte(`{"schema_version": 2, "venues": [], "extra": 1}`)},
		"instruments.json": {Data: []byte(`{"schema_version": 2, "instruments": []}`)},
		"listings.json":    {Data: []byte(`{"schema_version": 2, "listings": []}`)},
	}
	if _, err := LoadRegistryFS(badFS); err == nil {
		t.Fatalf("expected DisallowUnknownFields error")
	}
}

func TestCalendarsKRXNYSESessionsAnd24x7(t *testing.T) {
	if KRXEOD1800OffsetMicros != 9*3600*1_000_000 {
		t.Fatalf("unexpected KRXEOD1800OffsetMicros")
	}
	krx, err := CalendarByName("KRX")
	if err != nil || krx.Name() != "KRX" || krx.Is24x7() {
		t.Fatalf("CalendarByName(KRX) mismatch: (%v, %v)", krx, err)
	}
	if _, err := CalendarByName("CME"); !errors.Is(err, ErrUnknownCalendar) {
		t.Fatalf("expected ErrUnknownCalendar, got %v", err)
	}

	var zero timeline.Date
	if krx.IsTradingDay(zero) || !krx.AddTradingDays(zero, 1).IsZero() || !krx.PrevOrSameTradingDay(zero).IsZero() || !krx.NextOrSameTradingDay(zero).IsZero() || !krx.ExRightsDate(zero).IsZero() {
		t.Fatalf("KRX zero-date safety failed")
	}
	d2024 := timeline.MakeDate(2024, time.September, 13)
	if got := krx.AddTradingDays(d2024, 2); got.ISO() != "2024-09-20" {
		t.Fatalf("KRX T+2 across Chuseok = %s, want 2024-09-20", got.ISO())
	}
	if got := krx.ExRightsDate(timeline.MakeDate(2024, time.June, 30)); got.ISO() != "2024-06-27" {
		t.Fatalf("KRXExRightsDate(2024-06-30) = %s, want 2024-06-27", got.ISO())
	}
	if krx.SessionOpenMicros(d2024)+KRXEOD1800OffsetMicros != krx.DayStartMicros(d2024)+18*3600*1_000_000 {
		t.Fatalf("KRXEOD1800OffsetMicros mismatch")
	}
	if krx.TradingDateAt(krx.SessionCloseMicros(d2024)) != d2024 {
		t.Fatalf("KRX TradingDateAt mismatch")
	}
	if !krx.IsTradingDay(timeline.MakeDate(2025, time.July, 17)) || krx.IsTradingDay(timeline.MakeDate(2026, time.July, 17)) {
		t.Fatalf("Constitution Day 2026 cutover failed")
	}
	if krx.IsTradingDay(timeline.MakeDate(2031, time.March, 3)) {
		t.Fatalf("fallback 2031-03-03 substitute expected closed")
	}

	nyse, err := CalendarByName("NYSE")
	if err != nil || nyse.Name() != "NYSE" || nyse.Is24x7() {
		t.Fatalf("CalendarByName(NYSE) mismatch: (%v, %v)", nyse, err)
	}
	if nyse.IsTradingDay(zero) || !nyse.AddTradingDays(zero, 1).IsZero() || nyse.DayStartMicros(zero) != 0 || nyse.SessionOpenMicros(zero) != 0 || nyse.SessionCloseMicros(zero) != 0 {
		t.Fatalf("NYSE zero-date safety failed")
	}
	earlyThanksgiving := timeline.MakeDate(2024, time.November, 29)
	if nyse.SessionCloseMicros(earlyThanksgiving)-nyse.SessionOpenMicros(earlyThanksgiving) != (3*3600+30*60)*1_000_000 {
		t.Fatalf("day after Thanksgiving must close at 13:00 ET (3.5h session)")
	}
	earlyJuly3 := timeline.MakeDate(2024, time.July, 3)
	if nyse.SessionCloseMicros(earlyJuly3)-nyse.SessionOpenMicros(earlyJuly3) != (3*3600+30*60)*1_000_000 {
		t.Fatalf("2024-07-03 must close at 13:00 ET")
	}
	earlyXmasEve := timeline.MakeDate(2024, time.December, 24)
	if nyse.SessionCloseMicros(earlyXmasEve)-nyse.SessionOpenMicros(earlyXmasEve) != (3*3600+30*60)*1_000_000 {
		t.Fatalf("2024-12-24 must close at 13:00 ET")
	}
	regularDay := timeline.MakeDate(2024, time.July, 2)
	if nyse.SessionCloseMicros(regularDay)-nyse.SessionOpenMicros(regularDay) != (6*3600+30*60)*1_000_000 {
		t.Fatalf("2024-07-02 regular session must be 6.5h")
	}
	if nyse.TradingDateAt(nyse.SessionOpenMicros(regularDay)) != regularDay {
		t.Fatalf("NYSE TradingDateAt mismatch")
	}
	if nyse.DayStartMicros(regularDay) != time.Date(2024, time.July, 2, 4, 0, 0, 0, time.UTC).UnixMicro() {
		t.Fatalf("NYSE EDT DayStartMicros mismatch")
	}
	if nyse.IsTradingDay(timeline.MakeDate(2025, time.January, 9)) {
		t.Fatalf("2025-01-09 special NYSE closure expected closed")
	}

	c24, err := CalendarByName("24x7")
	if err != nil || c24.Name() != "24x7" || !c24.Is24x7() {
		t.Fatalf("CalendarByName(24x7) mismatch: (%v, %v)", c24, err)
	}
	dUTC := timeline.MakeDate(2025, time.January, 1)
	if !c24.IsTradingDay(dUTC) || c24.SessionCloseMicros(dUTC)-c24.SessionOpenMicros(dUTC) != 86_400_000_000 {
		t.Fatalf("24x7 session span mismatch")
	}
	if c24.TradingDateAt(c24.SessionOpenMicros(dUTC)) != dUTC || c24.AddTradingDays(dUTC, 1) != dUTC.AddDays(1) || c24.ExRightsDate(dUTC) != dUTC.AddDays(-1) {
		t.Fatalf("24x7 day arithmetic mismatch")
	}
	if c24.PrevOrSameTradingDay(dUTC) != dUTC || c24.NextOrSameTradingDay(dUTC) != dUTC {
		t.Fatalf("24x7 Prev/Next mismatch")
	}
}

func TestKRXRulesTickTaxLimitAndExRights(t *testing.T) {
	d2022 := timeline.MakeDate(2022, time.May, 10)
	d2024 := timeline.MakeDate(2024, time.July, 10)

	p29750, _ := fixed.Int128FromInt(29_750)
	if !IsOnKRXTickGrid(p29750, BoardKOSPI, d2024) {
		t.Fatalf("29750 must be on KRX grid")
	}
	pFrac, _ := fixed.ParseInt128("29750.5")
	if IsOnKRXTickGrid(pFrac, BoardKOSPI, d2024) {
		t.Fatalf("fractional KRW must fail KRX tick grid")
	}
	if got := KRXTickSize(fixed.Int128{}, BoardKOSPI, d2024); got != fixed.ScaleInt128 {
		t.Fatalf("non-positive tick size = %s, want 1", got)
	}
	p150k, _ := fixed.Int128FromInt(150_000)
	if got := KRXTickSize(p150k, BoardKOSDAQ, d2022); got.String() != "100" {
		t.Fatalf("pre-2023 KOSDAQ 150k tick = %s, want 100", got)
	}
	p1500, _ := fixed.Int128FromInt(1_500)
	if got := KRXTickSize(p1500, BoardETF, d2022); got.String() != "5" {
		t.Fatalf("pre-cutover ETF 1500 tick = %s, want 5", got)
	}
	if got := KRXTickSize(p1500, BoardETF, d2024); got.String() != "1" {
		t.Fatalf("post-cutover ETF 1500 tick = %s, want 1", got)
	}

	if KRXPriceLimitBps(timeline.MakeDate(2015, time.June, 14)).Int64() != 1500 {
		t.Fatalf("pre-2015-06-15 limit must be 1500 bps")
	}
	if KRXPriceLimitBps(timeline.MakeDate(2015, time.June, 15)).Int64() != 3000 {
		t.Fatalf("2015-06-15+ limit must be 3000 bps")
	}

	taxCases := []struct {
		board Board
		date  timeline.Date
		want  int64
	}{
		{BoardETF, d2024, 0},
		{BoardKOSPI, timeline.MakeDate(2019, time.June, 2), 30},
		{BoardKOSPI, timeline.MakeDate(2020, time.December, 30), 25},
		{BoardKOSDAQ, timeline.MakeDate(2022, time.December, 29), 23},
		{BoardKOSPI, timeline.MakeDate(2023, time.December, 28), 20},
		{BoardKOSDAQ, timeline.MakeDate(2024, time.May, 2), 18},
		{BoardKOSPI, timeline.MakeDate(2025, time.December, 30), 15},
		{BoardKOSPI, timeline.MakeDate(2026, time.January, 2), 20},
	}
	for _, tc := range taxCases {
		if got := KRXSellTaxBps(tc.board, tc.date).Int64(); got != tc.want {
			t.Fatalf("KRXSellTaxBps(%s, %s) = %d, want %d", tc.board, tc.date.ISO(), got, tc.want)
		}
	}

	p50k, _ := fixed.Int128FromInt(50_000)
	p35k, _ := fixed.Int128FromInt(35_000)
	if _, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: fixed.Int128{}, IssuePrice: p35k, Num: 1, Den: 4, Board: BoardKOSPI, ExDate: d2024}); ok {
		t.Fatalf("zero prev close must fail")
	}
	gotExact, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: p50k, IssuePrice: p35k, Num: 1, Den: 4, Board: BoardKOSPI, ExDate: d2024})
	if !ok || gotExact.String() != "47000" {
		t.Fatalf("KRXExRightsBasePrice exact = (%s, %v), want 47000", gotExact, ok)
	}
	p20k, _ := fixed.Int128FromInt(20_000)
	p19980, _ := fixed.Int128FromInt(19_980)
	gotBoundary, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: p20k, IssuePrice: p19980, Num: 1, Den: 4, Board: BoardKOSPI, ExDate: d2024})
	if !ok || gotBoundary.String() != "20000" || !IsOnKRXTickGrid(gotBoundary, BoardKOSPI, d2024) {
		t.Fatalf("KRXExRightsBasePrice boundary = (%s, %v)", gotBoundary, ok)
	}
	gotHuge, ok := KRXExRightsBasePrice(ExRightsRequest{PrevClose: p50k, IssuePrice: p35k, Num: math.MaxInt64, Den: math.MaxInt64, Board: BoardKOSPI, ExDate: d2024})
	if !ok || gotHuge.String() != "42500" {
		t.Fatalf("KRXExRightsBasePrice huge = (%s, %v), want 42500", gotHuge, ok)
	}
}

func makeTestBar(t *testing.T, d timeline.Date, o, h, l, c, prev, vol int64, flags uint16) timeline.BarPayload {
	t.Helper()
	i128 := func(n int64) fixed.Int128 {
		v, err := fixed.Int128FromInt(n)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	return timeline.BarPayload{
		Symbol:    "005930",
		Date:      d,
		Open:      i128(o),
		High:      i128(h),
		Low:       i128(l),
		Close:     i128(c),
		PrevClose: i128(prev),
		Volume:    i128(vol),
		Flags:     flags,
	}
}

func TestKRXBarHygieneAll11StatesAndClosingAuctionLock(t *testing.T) {
	d2024 := timeline.MakeDate(2024, time.June, 13)
	raw := timeline.FactFlagBarVerifiedRaw

	wantNames := map[BarHygiene]string{
		HygieneOK:             "ok",
		HygieneZeroPrice:      "zero_price",
		HygieneOHLCOrder:      "ohlc_order",
		HygieneOffTickGrid:    "off_tick_grid",
		HygieneNegativeVolume: "negative_volume",
		HygieneZeroVolume:     "zero_volume",
		HygieneHalted:         "halted",
		HygieneDelisted:       "delisted",
		HygieneVITriggered:    "vi_triggered",
		HygieneUnverifiedRaw:  "unverified_raw",
		HygieneLimitLock:      "limit_lock",
		BarHygiene(99):        "unknown",
	}
	for h, want := range wantNames {
		if got := h.String(); got != want {
			t.Fatalf("BarHygiene(%d).String() = %q, want %q", h, got, want)
		}
	}

	hygieneCases := []struct {
		name  string
		bar   timeline.BarPayload
		board Board
		isBuy bool
		want  BarHygiene
	}{
		{"ok", makeTestBar(t, d2024, 50_000, 51_000, 49_500, 50_500, 50_000, 1_000, raw), BoardKOSPI, true, HygieneOK},
		{"delisted", makeTestBar(t, d2024, 50_000, 51_000, 49_500, 50_500, 50_000, 1_000, raw|timeline.FactFlagBarDelisted), BoardKOSPI, true, HygieneDelisted},
		{"zero_price", makeTestBar(t, d2024, 0, 51_000, 49_500, 50_500, 50_000, 1_000, raw), BoardKOSPI, true, HygieneZeroPrice},
		{"ohlc_order", makeTestBar(t, d2024, 50_000, 50_500, 50_100, 50_200, 50_000, 1_000, raw), BoardKOSPI, true, HygieneOHLCOrder},
		{"negative_volume", makeTestBar(t, d2024, 50_000, 51_000, 49_500, 50_500, 50_000, -1, raw), BoardKOSPI, true, HygieneNegativeVolume},
		{"halted", makeTestBar(t, d2024, 50_000, 51_000, 49_500, 50_500, 50_000, 1_000, raw|timeline.FactFlagBarHalted), BoardKOSPI, true, HygieneHalted},
		{"zero_volume", makeTestBar(t, d2024, 50_000, 51_000, 49_500, 50_500, 50_000, 0, raw), BoardKOSPI, true, HygieneZeroVolume},
		{"vi_triggered", makeTestBar(t, d2024, 50_000, 51_000, 49_500, 50_500, 50_000, 1_000, raw|timeline.FactFlagBarVITriggered), BoardKOSPI, true, HygieneVITriggered},
		{"unverified_raw", makeTestBar(t, d2024, 50_000, 51_000, 49_500, 50_500, 50_000, 1_000, 0), BoardKOSPI, true, HygieneUnverifiedRaw},
		{"off_tick_grid", makeTestBar(t, d2024, 35_003, 35_005, 35_000, 35_005, 35_000, 1_000, raw), BoardETF, true, HygieneOffTickGrid},
		{"non_krx_skips_tick_grid", makeTestBar(t, d2024, 100, 100, 100, 100, 0, 1_000, raw), BoardUS, true, HygieneOK},
		{"flat_missing_prev_close", makeTestBar(t, d2024, 50_000, 50_000, 50_000, 50_000, 0, 1_000, raw), BoardKOSPI, true, HygieneLimitLock},
		{"flat_limit_up_buy", makeTestBar(t, d2024, 13_000, 13_000, 13_000, 13_000, 10_000, 1_000, raw), BoardKOSPI, true, HygieneLimitLock},
		{"flat_limit_up_sell_ok", makeTestBar(t, d2024, 13_000, 13_000, 13_000, 13_000, 10_000, 1_000, raw), BoardKOSPI, false, HygieneOK},
		{"flat_limit_down_sell", makeTestBar(t, d2024, 7_000, 7_000, 7_000, 7_000, 10_000, 1_000, raw), BoardKOSPI, false, HygieneLimitLock},
		{"flat_limit_down_buy_ok", makeTestBar(t, d2024, 7_000, 7_000, 7_000, 7_000, 10_000, 1_000, raw), BoardKOSPI, true, HygieneOK},
	}
	for _, tc := range hygieneCases {
		if got := CheckKRXBarHygiene(tc.bar, tc.board, tc.isBuy); got != tc.want {
			t.Fatalf("%s: CheckKRXBarHygiene = %s, want %s", tc.name, got, tc.want)
		}
	}

	lockCases := []struct {
		name     string
		bar      timeline.BarPayload
		board    Board
		buyWant  bool
		sellWant bool
	}{
		{"kosdaq_limit_up_46850", makeTestBar(t, d2024, 37_900, 46_850, 37_450, 46_850, 36_050, 1_000, raw), BoardKOSDAQ, true, false},
		{"kosdaq_one_tick_below_limit_up", makeTestBar(t, d2024, 37_900, 46_850, 37_450, 46_800, 36_050, 1_000, raw), BoardKOSDAQ, false, false},
		{"kospi_limit_down_1081000", makeTestBar(t, timeline.MakeDate(2024, time.October, 30), 1_486_000, 1_519_000, 1_081_000, 1_081_000, 1_543_000, 1_000, raw), BoardKOSPI, false, true},
		{"legacy_limit_down_width_5760", makeTestBar(t, timeline.MakeDate(2023, time.January, 2), 4_500, 4_600, 4_040, 4_040, 5_760, 1_000, raw), BoardKOSPI, false, true},
		{"legacy_one_tick_above_limit_down_5760", makeTestBar(t, timeline.MakeDate(2023, time.January, 2), 4_500, 4_600, 4_040, 4_045, 5_760, 1_000, raw), BoardKOSPI, false, false},
		{"band_crossing_limit_up_20000", makeTestBar(t, d2024, 15_500, 20_000, 15_500, 20_000, 15_400, 1_000, raw), BoardKOSPI, true, false},
		{"etf_limit_up_13000", makeTestBar(t, d2024, 10_100, 13_000, 10_050, 13_000, 10_000, 1_000, raw), BoardETF, true, false},
		{"pre_2015_band_15pct", makeTestBar(t, timeline.MakeDate(2015, time.June, 12), 10_100, 11_500, 10_050, 11_500, 10_000, 1_000, raw), BoardKOSPI, true, false},
		{"post_2015_band_30pct", makeTestBar(t, timeline.MakeDate(2015, time.June, 15), 10_100, 11_500, 10_050, 11_500, 10_000, 1_000, raw), BoardKOSPI, false, false},
		{"missing_prev_close_high", makeTestBar(t, d2024, 10_000, 12_000, 9_000, 12_000, 0, 1_000, raw), BoardKOSPI, true, false},
		{"missing_prev_close_low", makeTestBar(t, d2024, 10_000, 12_000, 9_000, 9_000, 0, 1_000, raw), BoardKOSPI, false, true},
		{"us_board_unlocked", makeTestBar(t, d2024, 100, 200, 100, 200, 100, 1_000, raw), BoardUS, false, false},
	}
	for _, tc := range lockCases {
		if got := CheckKRXClosingAuctionLock(tc.bar, tc.board, true); got != tc.buyWant {
			t.Fatalf("%s buy: got %v, want %v", tc.name, got, tc.buyWant)
		}
		if got := CheckKRXClosingAuctionLock(tc.bar, tc.board, false); got != tc.sellWant {
			t.Fatalf("%s sell: got %v, want %v", tc.name, got, tc.sellWant)
		}
	}
}
