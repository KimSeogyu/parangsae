package ledger

import (
	"errors"
	"testing"
	"time"

	"github.com/KimSeogyu/parangsae/internal/fixed"
	"github.com/KimSeogyu/parangsae/internal/spec"
	"github.com/KimSeogyu/parangsae/internal/timeline"
)

func TestRedteamHardeningSentinelErrorsAndValidation(t *testing.T) {
	reg := buildTestRegistry(t)
	krxStock := spec.InstrumentID{VenueID: spec.VenueIDKRX, MarketType: spec.MarketEquity, NativeSymbol: "005930"}
	interner := newKRXInterner(krxStock)
	g, err := NewGLControl(spec.Realm{VenueID: spec.VenueIDKRX, Env: spec.EnvBacktest, AccountID: "acct_rt"}, reg, interner, nil)
	if err != nil {
		t.Fatal(err)
	}
	t0 := testTimeUs(2024, time.March, 4, 2)
	_, _ = g.ApplyBootstrap(BootstrapRequest{
		AvailUs: t0, DefaultSleeveID: "s1",
		SettledBalances: map[spec.AssetID]fixed.Int128{spec.AssetKRW: mustInt128(1_000_000)},
	})

	if _, err := g.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideBuy, Qty: mustInt128(10), Price: mustInt128(10_000),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ApplyFill(FillPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideSell, Qty: mustInt128(15), Price: mustInt128(10_000),
	}); !errors.Is(err, ErrSpotZeroCrossUnsupported) {
		t.Fatalf("expected ErrSpotZeroCrossUnsupported, got %v", err)
	}

	if _, err := AccrueDailyCompoundFloor(mustInt128(-1), fixed.MustBps(100), 1); !errors.Is(err, fixed.ErrNegative) {
		t.Fatalf("expected ErrNegative on negative principal, got %v", err)
	}
	if _, err := AccrueDailyCompoundFloor(mustInt128(100), fixed.BpsZero, -1); !errors.Is(err, fixed.ErrNegative) {
		t.Fatalf("expected ErrNegative on negative days, got %v", err)
	}
	if _, err := fixed.NewBps(-1); !errors.Is(err, fixed.ErrInvalidBps) {
		t.Fatalf("expected ErrInvalidBps, got %v", err)
	}
	sub, err := AccrueDailyCompoundFloor(fixed.Int128FromRaw(10), fixed.MustBps(100), 1)
	if err != nil || !sub.IsZero() {
		t.Fatalf("expected 0 floor interest for sub-ULP principal, got %s err=%v", sub, err)
	}

	badSnap, err := g.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	badSnap.Balances[CoAKey{Realm: g.realm, SleeveID: "s1", AssetID: spec.AssetKRW, Bucket: BucketSettledCash}] = mustInt128(9_999_999)
	if err := g.Restore(badSnap); !errors.Is(err, ErrConservationViolation) {
		t.Fatalf("expected ErrConservationViolation on tampered snapshot restore, got %v", err)
	}

	ovrAmt := mustInt128(100)
	if _, err := g.ApplySettlement(SettlementRequest{AvailUs: t0, SleeveID: "s1", Asset: spec.AssetKRW, SettledOverride: &ovrAmt}); !errors.Is(err, ErrInsufficientCash) {
		t.Fatalf("expected ErrInsufficientCash on settlement override > unsettled, got %v", err)
	}

	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionKind(999),
	}); !errors.Is(err, timeline.ErrInvalidCorpActionKind) {
		t.Fatalf("expected ErrInvalidCorpActionKind, got %v", err)
	}

	_, _ = g.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideSell, Qty: mustInt128(10), Price: mustInt128(10_000)})
	if _, err := g.ApplyFill(FillPosting{AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Side: spec.SideSell, Qty: mustInt128(10), Price: mustInt128(10_000)}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ApplyCorpAction(CorpActionPosting{
		AvailUs: t0, SleeveID: "s1", InstrumentID: krxStock, Kind: timeline.CorpActionReverseSplit, Num: 1, Den: 3,
	}); !errors.Is(err, ErrShortCorpActionConflict) {
		t.Fatalf("expected ErrShortCorpActionConflict on non-integer short split, got %v", err)
	}

	if _, err := g.shortMaturityAvailUs(t0, 0); !errors.Is(err, ErrInvalidShortMaturity) {
		t.Fatalf("expected ErrInvalidShortMaturity on 0 days, got %v", err)
	}
	if _, err := g.shortMaturityAvailUs(t0, 366); !errors.Is(err, ErrInvalidShortMaturity) {
		t.Fatalf("expected ErrInvalidShortMaturity on 366 days, got %v", err)
	}
}
