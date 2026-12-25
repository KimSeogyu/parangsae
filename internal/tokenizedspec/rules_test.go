package tokenizedspec_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
	"github.com/KimSeogyu/parangsae/internal/tokenizedspec"
)

func i128(t *testing.T, s string) fixed.Int128 {
	t.Helper()
	v, err := fixed.ParseInt128(s)
	if err != nil {
		t.Fatalf("ParseInt128(%q): %v", s, err)
	}
	return v
}

func loadHLTokenizedFixture(t *testing.T) (spec.VenueSpec, spec.InstrumentSpec, spec.ListingSpec) {
	t.Helper()
	reg, err := spec.LoadRegistry(filepath.Join("..", "..", "spec", "markets"))
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	venue, err := reg.Venue(spec.VenueIDHyperliquid)
	if err != nil {
		t.Fatalf("Venue(HYPERLIQUID): %v", err)
	}
	nvdaID := spec.InstrumentID{VenueID: spec.VenueIDHyperliquid, MarketType: spec.MarketPerp, NativeSymbol: "NVDA"}
	inst, err := reg.Instrument(nvdaID, spec.BoardPERP)
	if err != nil {
		t.Fatalf("Instrument(NVDA): %v", err)
	}
	ts := time.Date(2025, 6, 3, 15, 0, 0, 0, time.UTC).UnixMicro()
	listing, err := reg.ListingAt(nvdaID, spec.BoardPERP, ts)
	if err != nil {
		t.Fatalf("ListingAt(NVDA): %v", err)
	}
	return venue, inst, listing
}

func nyseDateClose(t *testing.T, year int, month time.Month, day int) (int64, int64) {
	t.Helper()
	cal, err := spec.CalendarByName("NYSE")
	if err != nil {
		t.Fatal(err)
	}
	d := timeline.MakeDate(year, month, day)
	return cal.SessionOpenMicros(d), cal.SessionCloseMicros(d)
}

func TestConfigValidationAndValidateRunConfig(t *testing.T) {
	steps := []tokenizedspec.RampStep{
		{MinutesBeforeClose: 60, MaxLeverageBps: fixed.NewSignedBps(50000), MaxGrossNotionalBps: fixed.NewSignedBps(20000)},
		{MinutesBeforeClose: 10, MaxLeverageBps: fixed.NewSignedBps(0), MaxGrossNotionalBps: fixed.NewSignedBps(0)},
	}
	p, err := tokenizedspec.NewProvider(tokenizedspec.Config{
		MaxOracleDivergenceBps: fixed.MustBps(200),
		PreCloseRampSteps:      steps,
	})
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	steps[1].MinutesBeforeClose = 0
	if p.MarginRules() != nil {
		t.Fatalf("tokenizedspec MarginRules must be nil")
	}
	if err := p.ValidateRunConfig("5m", 1); err != nil {
		t.Fatalf("5m delay=1 (10m >= 10m) failed: %v", err)
	}
	if err := p.ValidateRunConfig("1m", 0); err != nil {
		t.Fatalf("1m delay=0 failed: %v", err)
	}
	if err := p.ValidateRunConfig("15m", 0); !errors.Is(err, tokenizedspec.ErrInvalidConfig) {
		t.Fatalf("15m zero-gross < 15m expected ErrInvalidConfig, got %v", err)
	}
	if err := p.ValidateRunConfig("5m", 2); !errors.Is(err, tokenizedspec.ErrInvalidConfig) {
		t.Fatalf("5m delay=2 (10m < 15m) expected ErrInvalidConfig, got %v", err)
	}
	if err := p.ValidateRunConfig("1h", 1); !errors.Is(err, tokenizedspec.ErrInvalidConfig) {
		t.Fatalf("1h zero-gross 10m < 2h expected ErrInvalidConfig, got %v", err)
	}
	if err := p.ValidateRunConfig("1d", 0); !errors.Is(err, tokenizedspec.ErrInvalidConfig) {
		t.Fatalf("1d zero-gross 10m < 24h expected ErrInvalidConfig, got %v", err)
	}
	if err := p.ValidateRunConfig("4h", 1); !errors.Is(err, tokenizedspec.ErrInvalidConfig) {
		t.Fatalf("unsupported bar interval expected ErrInvalidConfig, got %v", err)
	}
	if err := p.ValidateRunConfig("1m", -1); !errors.Is(err, tokenizedspec.ErrInvalidConfig) {
		t.Fatalf("negative fillDelayBars expected ErrInvalidConfig, got %v", err)
	}

	badConfigs := []tokenizedspec.Config{
		{PreCloseRampSteps: []tokenizedspec.RampStep{{MinutesBeforeClose: -1}}},
		{PreCloseRampSteps: []tokenizedspec.RampStep{{MinutesBeforeClose: 5, MaxLeverageBps: fixed.NewSignedBps(-1)}}},
		{PreCloseRampSteps: []tokenizedspec.RampStep{{MinutesBeforeClose: 5, MaxGrossNotionalBps: fixed.NewSignedBps(-1)}}},
	}
	for i, cfg := range badConfigs {
		if _, err := tokenizedspec.NewProvider(cfg); !errors.Is(err, tokenizedspec.ErrInvalidConfig) {
			t.Fatalf("badConfig[%d] expected ErrInvalidConfig, got %v", i, err)
		}
	}
}

func TestCheckEntryAllGuards(t *testing.T) {
	venue, inst, listing := loadHLTokenizedFixture(t)
	openUs, closeUs := nyseDateClose(t, 2025, time.June, 3)

	p, err := tokenizedspec.NewProvider(tokenizedspec.Config{
		MaxOracleDivergenceBps: fixed.MustBps(200),
		PreCloseRampSteps: []tokenizedspec.RampStep{
			{MinutesBeforeClose: 60, MaxLeverageBps: fixed.NewSignedBps(50000), MaxGrossNotionalBps: fixed.NewSignedBps(30000)},
			{MinutesBeforeClose: 30, MaxLeverageBps: fixed.NewSignedBps(20000), MaxGrossNotionalBps: fixed.NewSignedBps(25000)},
			{MinutesBeforeClose: 10, MaxLeverageBps: fixed.NewSignedBps(10000), MaxGrossNotionalBps: fixed.NewSignedBps(10000)},
			{MinutesBeforeClose: 5, MaxLeverageBps: fixed.NewSignedBps(0), MaxGrossNotionalBps: fixed.NewSignedBps(0)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rule := p.PreTradeRiskRules()[0]

	baseCtx := spec.PreTradeContext{
		Instrument:         inst,
		Venue:              venue,
		Listing:            listing,
		AvailUs:            openUs + 30*60_000_000,
		Side:               spec.SideBuy,
		OrderQty:           i128(t, "10"),
		MarkPrice:          i128(t, "100"),
		UnderlyingRefClose: i128(t, "100"),
		AccountEquity:      i128(t, "1000"),
	}
	if err := rule.CheckEntry(baseCtx); err != nil {
		t.Fatalf("valid open entry failed: %v", err)
	}

	nonTok := baseCtx
	nonTok.Instrument.AssetClass = spec.AssetCryptoSpotPerp
	nonTok.AvailUs = closeUs
	if err := rule.CheckEntry(nonTok); err != nil {
		t.Fatalf("non-tokenized instrument must skip, got %v", err)
	}

	badQuote := baseCtx
	badQuote.Listing.QuoteAsset = spec.AssetUSDT
	if err := rule.CheckEntry(badQuote); !errors.Is(err, tokenizedspec.ErrQuoteCurrencyMismatch) {
		t.Fatalf("quote mismatch got %v", err)
	}

	reduceCtx := baseCtx
	reduceCtx.ReduceOnly = true
	reduceCtx.AvailUs = closeUs + 60_000_000
	reduceCtx.UnderlyingRefClose = fixed.Int128{}
	if err := rule.CheckEntry(reduceCtx); err != nil {
		t.Fatalf("ReduceOnly must bypass closed/divergence guards, got %v", err)
	}

	badSide := baseCtx
	badSide.Side = spec.Side("invalid")
	if err := rule.CheckEntry(badSide); !errors.Is(err, tokenizedspec.ErrInvalidConfig) {
		t.Fatalf("invalid side got %v", err)
	}
	zeroQty := baseCtx
	zeroQty.OrderQty = fixed.Int128{}
	if err := rule.CheckEntry(zeroQty); !errors.Is(err, tokenizedspec.ErrInvalidConfig) {
		t.Fatalf("zero qty got %v", err)
	}

	satOpen, _ := nyseDateClose(t, 2025, time.June, 7)
	earlyOpen, earlyClose := nyseDateClose(t, 2024, time.November, 29)
	closedTimes := []int64{
		openUs - 1,
		closeUs,
		closeUs + 60_000_000,
		satOpen + 3600_000_000,
		earlyOpen + 4*3600*1_000_000,
		earlyClose,
	}
	for _, ts := range closedTimes {
		c := baseCtx
		c.AvailUs = ts
		if err := rule.CheckEntry(c); !errors.Is(err, tokenizedspec.ErrUnderlyingClosed) {
			t.Fatalf("ts=%d expected ErrUnderlyingClosed, got %v", ts, err)
		}
	}

	ramp2x := baseCtx
	ramp2x.AvailUs = closeUs - 20*60_000_000
	ramp2x.OrderQty = i128(t, "20")
	if err := rule.CheckEntry(ramp2x); err != nil {
		t.Fatalf("exact 2x lev inside 30m step should pass, got %v", err)
	}
	ramp2xBad := ramp2x
	ramp2xBad.OrderQty = i128(t, "20.001")
	if err := rule.CheckEntry(ramp2xBad); !errors.Is(err, tokenizedspec.ErrPreCloseRampExceeded) {
		t.Fatalf("above 2x lev inside 30m step got %v", err)
	}

	rampGrossBad := ramp2x
	rampGrossBad.OrderQty = i128(t, "10")
	rampGrossBad.OtherPositionsGrossNotional = i128(t, "1500.01")
	if err := rule.CheckEntry(rampGrossBad); !errors.Is(err, tokenizedspec.ErrPreCloseRampExceeded) {
		t.Fatalf("gross notional > 2.5x got %v", err)
	}

	rampZeroMark := ramp2x
	rampZeroMark.MarkPrice = fixed.Int128{}
	if err := rule.CheckEntry(rampZeroMark); !errors.Is(err, tokenizedspec.ErrPreCloseRampExceeded) {
		t.Fatalf("Guard 2 MarkPrice <= 0 got %v", err)
	}
	rampZeroEq := ramp2x
	rampZeroEq.AccountEquity = fixed.Int128{}
	if err := rule.CheckEntry(rampZeroEq); !errors.Is(err, tokenizedspec.ErrPreCloseRampExceeded) {
		t.Fatalf("Guard 2 AccountEquity <= 0 got %v", err)
	}

	rampZeroStep := baseCtx
	rampZeroStep.AvailUs = closeUs - 3*60_000_000
	rampZeroStep.OrderQty = i128(t, "0.001")
	if err := rule.CheckEntry(rampZeroStep); !errors.Is(err, tokenizedspec.ErrPreCloseRampExceeded) {
		t.Fatalf("0x final ramp entry got %v", err)
	}

	divExact := baseCtx
	divExact.MarkPrice = i128(t, "102")
	if err := rule.CheckEntry(divExact); err != nil {
		t.Fatalf("exact 200bps oracle divergence should pass, got %v", err)
	}
	divExceeded := baseCtx
	divExceeded.MarkPrice = i128(t, "102.0001")
	if err := rule.CheckEntry(divExceeded); !errors.Is(err, tokenizedspec.ErrOracleDivergence) {
		t.Fatalf("200.01bps divergence got %v", err)
	}
	divZeroMark := baseCtx
	divZeroMark.MarkPrice = fixed.Int128{}
	if err := rule.CheckEntry(divZeroMark); !errors.Is(err, tokenizedspec.ErrOracleDivergence) {
		t.Fatalf("Guard 3 MarkPrice <= 0 got %v", err)
	}
	divZeroRef := baseCtx
	divZeroRef.UnderlyingRefClose = fixed.Int128{}
	if err := rule.CheckEntry(divZeroRef); !errors.Is(err, tokenizedspec.ErrOracleDivergence) {
		t.Fatalf("Guard 3 UnderlyingRefClose <= 0 got %v", err)
	}
}

func TestMaxPositionAbsQtyAndTieBreaking(t *testing.T) {
	venue, inst, listing := loadHLTokenizedFixture(t)
	openUs, closeUs := nyseDateClose(t, 2025, time.June, 3)

	p, err := tokenizedspec.NewProvider(tokenizedspec.Config{
		MaxOracleDivergenceBps: fixed.MustBps(200),
		PreCloseRampSteps: []tokenizedspec.RampStep{
			{MinutesBeforeClose: 60, MaxLeverageBps: fixed.NewSignedBps(50000), MaxGrossNotionalBps: fixed.NewSignedBps(30000)},
			{MinutesBeforeClose: 30, MaxLeverageBps: fixed.NewSignedBps(20000), MaxGrossNotionalBps: fixed.NewSignedBps(15000)},
			{MinutesBeforeClose: 5, MaxLeverageBps: fixed.NewSignedBps(10000), MaxGrossNotionalBps: fixed.NewSignedBps(10000)},
			{MinutesBeforeClose: 5, MaxLeverageBps: fixed.NewSignedBps(5000), MaxGrossNotionalBps: fixed.NewSignedBps(0)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	posRule := p.PositionRiskRules()[0]

	baseCtx := spec.PositionRiskContext{
		Instrument:         inst,
		Venue:              venue,
		Listing:            listing,
		AvailUs:            openUs + 30*60_000_000,
		MarkPrice:          i128(t, "150"),
		AccountEquity:      i128(t, "1000"),
		CurrentPositionQty: i128(t, "10"),
	}

	nonTok := baseCtx
	nonTok.Instrument.AssetClass = spec.AssetCryptoSpotPerp
	if lim, err := posRule.MaxPositionAbsQty(nonTok); err != nil || lim != nil {
		t.Fatalf("non-tokenized expected (nil, nil), got (%v, %v)", lim, err)
	}

	badQuote := baseCtx
	badQuote.Listing.QuoteAsset = spec.AssetUSDT
	if _, err := posRule.MaxPositionAbsQty(badQuote); !errors.Is(err, tokenizedspec.ErrQuoteCurrencyMismatch) {
		t.Fatalf("quote mismatch got %v", err)
	}

	zeroEq := baseCtx
	zeroEq.AccountEquity = fixed.Int128{}
	zeroEq.MarkPrice = fixed.Int128{}
	if lim, err := posRule.MaxPositionAbsQty(zeroEq); err != nil || lim == nil || !lim.IsZero() {
		t.Fatalf("equity<=0 with MarkPrice=0 must return (&0, nil), got (%v, %v)", lim, err)
	}

	if lim, err := posRule.MaxPositionAbsQty(baseCtx); err != nil || lim != nil {
		t.Fatalf("outside ramp expected (nil, nil), got (%v, %v)", lim, err)
	}

	closedZeroFinal := baseCtx
	closedZeroFinal.AvailUs = closeUs + 60_000_000
	closedZeroFinal.MarkPrice = fixed.Int128{}
	if lim, err := posRule.MaxPositionAbsQty(closedZeroFinal); err != nil || lim == nil || !lim.IsZero() {
		t.Fatalf("closed with final MaxGross=0 (tie-broken) must return (&0, nil), got (%v, %v)", lim, err)
	}

	openZeroStep := baseCtx
	openZeroStep.AvailUs = closeUs - 3*60_000_000
	openZeroStep.MarkPrice = fixed.Int128{}
	if lim, err := posRule.MaxPositionAbsQty(openZeroStep); err != nil || lim == nil || !lim.IsZero() {
		t.Fatalf("active 0-gross ramp with MarkPrice=0 must return (&0, nil), got (%v, %v)", lim, err)
	}

	inRamp := baseCtx
	inRamp.AvailUs = closeUs - 20*60_000_000
	inRamp.MarkPrice = i128(t, "150")
	inRamp.AccountEquity = i128(t, "1000")
	inRamp.CurrentPositionQty = i128(t, "5")
	lim, err := posRule.MaxPositionAbsQty(inRamp)
	if err != nil || lim == nil || lim.String() != "13.333" {
		t.Fatalf("2x ramp lot-stepped limit = (%v, %v), want 13.333", lim, err)
	}

	withOthers := inRamp
	withOthers.CurrentPositionQty = i128(t, "-10")
	withOthers.OtherPositionsGrossNotional = i128(t, "1500")
	limGross, err := posRule.MaxPositionAbsQty(withOthers)
	if err != nil || limGross == nil || limGross.String() != "5" {
		t.Fatalf("portfolio gross trim limit = (%v, %v), want 5", limGross, err)
	}

	badMark := inRamp
	badMark.MarkPrice = fixed.Int128{}
	if _, err := posRule.MaxPositionAbsQty(badMark); !errors.Is(err, tokenizedspec.ErrInvalidConfig) {
		t.Fatalf("active positive ramp with MarkPrice=0 expected ErrInvalidConfig, got %v", err)
	}

	pNonZeroClosed, err := tokenizedspec.NewProvider(tokenizedspec.Config{
		MaxOracleDivergenceBps: fixed.MustBps(200),
		PreCloseRampSteps: []tokenizedspec.RampStep{
			{MinutesBeforeClose: 5, MaxLeverageBps: fixed.NewSignedBps(10000), MaxGrossNotionalBps: fixed.NewSignedBps(10000)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if lim, err := pNonZeroClosed.PositionRiskRules()[0].MaxPositionAbsQty(closedZeroFinal); err != nil || lim != nil {
		t.Fatalf("closed with non-zero final ramp expected (nil, nil), got (%v, %v)", lim, err)
	}
}
