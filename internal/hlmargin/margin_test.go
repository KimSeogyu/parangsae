package hlmargin_test

import (
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/hlmargin"
	"github.com/KimSeogyu/parangsae/internal/spec"
)

func i128(t *testing.T, s string) fixed.Int128 {
	t.Helper()
	v, err := fixed.ParseInt128(s)
	if err != nil {
		t.Fatalf("ParseInt128(%q): %v", s, err)
	}
	return v
}

func TestProviderInterfaceAndMarginCross(t *testing.T) {
	p := hlmargin.NewProvider()
	rules := p.MarginRules()
	if len(rules) != 1 || rules[spec.VenueIDHyperliquid] == nil {
		t.Fatalf("expected only HYPERLIQUID margin rule, got %+v", rules)
	}
	if _, hasBinance := rules[spec.VenueIDBinance]; hasBinance {
		t.Fatalf("hlmargin must not register BINANCE rule")
	}
	if len(p.PreTradeRiskRules()) != 0 || len(p.PositionRiskRules()) != 0 {
		t.Fatalf("expected nil risk rules from hlmargin")
	}
	if err := p.ValidateRunConfig("1h", 1); err != nil {
		t.Fatalf("ValidateRunConfig: %v", err)
	}

	reg, err := spec.LoadRegistry(filepath.Join("..", "..", "spec", "markets"))
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	ts := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC).UnixMicro()
	btcListing, err := reg.ListingAt(spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "BTC"}, spec.BoardPERP, ts)
	if err != nil {
		t.Fatalf("ListingAt BTC: %v", err)
	}

	rule := rules[spec.VenueIDHyperliquid]

	zeroIM, err := rule.InitialMargin(spec.MarginContext{
		Listing:       btcListing,
		PositionQty:   i128(t, "1"),
		OrderDeltaQty: i128(t, "-1"),
		MarkPrice:     fixed.Int128{},
	})
	if err != nil || !zeroIM.IsZero() {
		t.Fatalf("flat post-qty InitialMargin = (%s, %v), want 0", zeroIM, err)
	}
	zeroMM, err := rule.MaintenanceMargin(spec.MarginContext{
		Listing:       btcListing,
		PositionQty:   i128(t, "1"),
		OrderDeltaQty: i128(t, "-1"),
	})
	if err != nil || !zeroMM.IsZero() {
		t.Fatalf("flat post-qty MaintenanceMargin = (%s, %v), want 0", zeroMM, err)
	}

	ctx := spec.MarginContext{
		Listing:       btcListing,
		PositionQty:   fixed.Int128{},
		OrderDeltaQty: i128(t, "0.5"),
		MarkPrice:     i128(t, "80000"),
	}
	im, err := rule.InitialMargin(ctx)
	if err != nil || im.String() != "1000" {
		t.Fatalf("Cross IM = (%s, %v), want 1000", im, err)
	}
	mm, err := rule.MaintenanceMargin(ctx)
	if err != nil || mm.String() != "500" {
		t.Fatalf("Cross MM = (%s, %v), want 500", mm, err)
	}

	oddTierListing := btcListing
	oddTierListing.MarginTiers = []spec.MarginTier{{
		MaxNotional: i128(t, "1000000"),
		IMRBps:      fixed.MustBps(1000),
		MMRBps:      fixed.MustBps(500),
		MaxLeverage: fixed.Int128FromRaw(3 * fixed.Scale),
	}}
	oddCtx := spec.MarginContext{
		Listing:       oddTierListing,
		MarginMode:    spec.MarginCross,
		OrderDeltaQty: fixed.Int128FromRaw(9),
		MarkPrice:     fixed.ScaleInt128,
	}
	oddIM, err := rule.InitialMargin(oddCtx)
	if err != nil || oddIM != fixed.Int128FromRaw(3) {
		t.Fatalf("odd IM = (%v, %v), want raw 3", oddIM, err)
	}
	oddMM, err := rule.MaintenanceMargin(oddCtx)
	if err != nil || oddMM != fixed.Int128FromRaw(2) {
		t.Fatalf("odd MM = (%v, %v), want raw 2 (ceil(3/2))", oddMM, err)
	}
}

func TestMarginIsolatedMarketsAndDeductionContinuity(t *testing.T) {
	reg, err := spec.LoadRegistry(filepath.Join("..", "..", "spec", "markets"))
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	ts := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC).UnixMicro()
	nvdaInst, err := reg.Instrument(spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "NVDA"}, spec.BoardPERP)
	if err != nil || nvdaInst.AssetClass != spec.AssetTokenizedEquity {
		t.Fatalf("NVDA instrument = (%+v, %v)", nvdaInst, err)
	}
	nvdaList, err := reg.ListingAt(nvdaInst.InstrumentID, spec.BoardPERP, ts)
	if err != nil {
		t.Fatalf("NVDA listing: %v", err)
	}
	tslaList, err := reg.ListingAt(spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "TSLA"}, spec.BoardPERP, ts)
	if err != nil {
		t.Fatalf("TSLA listing: %v", err)
	}

	rule := hlmargin.NewProvider().MarginRules()[spec.VenueIDHyperliquid]

	nvdaCtx := spec.MarginContext{
		Listing:       nvdaList,
		PositionQty:   i128(t, "-100"),
		OrderDeltaQty: fixed.Int128{},
		MarkPrice:     i128(t, "150"),
	}
	nvdaIM, err := rule.InitialMargin(nvdaCtx)
	if err != nil || nvdaIM.String() != "1500" {
		t.Fatalf("NVDA isolated IM = (%s, %v), want 1500", nvdaIM, err)
	}
	nvdaMM, err := rule.MaintenanceMargin(nvdaCtx)
	if err != nil || nvdaMM.String() != "750" {
		t.Fatalf("NVDA isolated MM = (%s, %v), want 750", nvdaMM, err)
	}

	tslaCtx := spec.MarginContext{
		Listing:       tslaList,
		OrderDeltaQty: i128(t, "20000"),
		MarkPrice:     i128(t, "300"),
	}
	tslaIM, err := rule.InitialMargin(tslaCtx)
	if err != nil || tslaIM.String() != "700000" {
		t.Fatalf("TSLA tier2 IM = (%s, %v), want 700000", tslaIM, err)
	}
	tslaMM, err := rule.MaintenanceMargin(tslaCtx)
	if err != nil || tslaMM.String() != "350000" {
		t.Fatalf("TSLA tier2 MM = (%s, %v), want 350000", tslaMM, err)
	}

	derivedDedList := tslaList
	derivedDedList.MarginTiers = []spec.MarginTier{
		{
			MaxNotional: i128(t, "5000000"),
			IMRBps:      fixed.MustBps(1000),
			MMRBps:      fixed.MustBps(500),
			MaxLeverage: i128(t, "10"),
		},
		{
			MaxNotional:       i128(t, "25000000"),
			IMRBps:            fixed.MustBps(2000),
			MMRBps:            fixed.MustBps(1000),
			MaintenanceAmount: i128(t, "250000"),
			MaxLeverage:       i128(t, "5"),
		},
		{
			MaxNotional:       i128(t, "50000000"),
			IMRBps:            fixed.MustBps(2000),
			MMRBps:            fixed.MustBps(1000),
			MaintenanceAmount: i128(t, "250000"),
			MaxLeverage:       i128(t, "5"),
		},
	}
	derivedCtx := tslaCtx
	derivedCtx.Listing = derivedDedList
	derivedIM, err := rule.InitialMargin(derivedCtx)
	if err != nil || derivedIM.String() != "700000" {
		t.Fatalf("derived im_deduction tier2 IM = (%s, %v), want 700000", derivedIM, err)
	}
	tier3Ctx := derivedCtx
	tier3Ctx.OrderDeltaQty = i128(t, "100000")
	tier3IM, err := rule.InitialMargin(tier3Ctx)
	if err != nil || tier3IM.String() != "5500000" {
		t.Fatalf("derived im_deduction tier3 IM = (%s, %v), want 5500000", tier3IM, err)
	}

	clampList := nvdaList
	clampList.MarginTiers = []spec.MarginTier{{
		MaxNotional:       i128(t, "1000000"),
		IMRBps:            fixed.MustBps(1000),
		MMRBps:            fixed.MustBps(500),
		IMDeduction:       i128(t, "999999"),
		MaintenanceAmount: i128(t, "999999"),
		MaxLeverage:       i128(t, "10"),
	}}
	clampCtx := nvdaCtx
	clampCtx.Listing = clampList
	cIM, err := rule.InitialMargin(clampCtx)
	if err != nil || !cIM.IsZero() {
		t.Fatalf("clamped IM = (%s, %v), want 0", cIM, err)
	}
	cMM, err := rule.MaintenanceMargin(clampCtx)
	if err != nil || !cMM.IsZero() {
		t.Fatalf("clamped MM = (%s, %v), want 0", cMM, err)
	}
}

func TestMarginValidationErrors(t *testing.T) {
	rule := hlmargin.NewProvider().MarginRules()[spec.VenueIDHyperliquid]
	validTier := spec.MarginTier{
		MaxNotional: i128(t, "1000000"),
		IMRBps:      fixed.MustBps(1000),
		MMRBps:      fixed.MustBps(500),
		MaxLeverage: i128(t, "10"),
	}
	cases := []struct {
		name string
		ctx  spec.MarginContext
	}{
		{
			name: "non_positive_mark_price",
			ctx: spec.MarginContext{
				MarginMode:    spec.MarginCross,
				OrderDeltaQty: i128(t, "1"),
				MarkPrice:     fixed.Int128{},
				Listing:       spec.ListingSpec{MarginTiers: []spec.MarginTier{validTier}},
			},
		},
		{
			name: "empty_margin_tiers",
			ctx: spec.MarginContext{
				MarginMode:    spec.MarginCross,
				OrderDeltaQty: i128(t, "1"),
				MarkPrice:     i128(t, "100"),
			},
		},
		{
			name: "unsupported_margin_mode",
			ctx: spec.MarginContext{
				MarginMode:    spec.MarginCashOnly,
				OrderDeltaQty: i128(t, "1"),
				MarkPrice:     i128(t, "100"),
				Listing:       spec.ListingSpec{MarginTiers: []spec.MarginTier{validTier}},
			},
		},
		{
			name: "non_positive_max_leverage_cross",
			ctx: spec.MarginContext{
				MarginMode:    spec.MarginCross,
				OrderDeltaQty: i128(t, "1"),
				MarkPrice:     i128(t, "100"),
				Listing: spec.ListingSpec{MarginTiers: []spec.MarginTier{{
					MaxNotional: i128(t, "1000000"),
					IMRBps:      fixed.MustBps(1000),
					MMRBps:      fixed.MustBps(500),
				}}},
			},
		},
		{
			name: "position_add_overflow",
			ctx: spec.MarginContext{
				MarginMode:    spec.MarginCross,
				PositionQty:   fixed.Int128FromBytes16([16]byte{0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}),
				OrderDeltaQty: fixed.Int128FromRaw(1),
				MarkPrice:     i128(t, "100"),
				Listing:       spec.ListingSpec{MarginTiers: []spec.MarginTier{validTier}},
			},
		},
		{
			name: "min_int128_abs_overflow",
			ctx: spec.MarginContext{
				MarginMode:  spec.MarginCross,
				PositionQty: fixed.Int128FromBytes16([16]byte{0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}),
				MarkPrice:   i128(t, "100"),
				Listing:     spec.ListingSpec{MarginTiers: []spec.MarginTier{validTier}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := rule.InitialMargin(tc.ctx); !errors.Is(err, hlmargin.ErrInvalidMarginInput) {
				t.Fatalf("InitialMargin error = %v, want ErrInvalidMarginInput", err)
			}
			if _, err := rule.MaintenanceMargin(tc.ctx); !errors.Is(err, hlmargin.ErrInvalidMarginInput) {
				t.Fatalf("MaintenanceMargin error = %v, want ErrInvalidMarginInput", err)
			}
		})
	}
	_ = math.MaxInt64
}
